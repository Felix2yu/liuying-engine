package engine

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Felix2yu/liuying-engine/site"
)

// fakeAdapter 是最小适配器，用于验证注册表与引擎的路由行为。
type fakeAdapter struct {
	name  string
	hosts []string
	site  *site.Media
	err   error
}

func (f *fakeAdapter) Site() string { return f.name }

func (f *fakeAdapter) Match(rawURL string) bool {
	for _, h := range f.hosts {
		if len(rawURL) >= len(h) && rawURL[:len(h)] == h {
			return true
		}
	}
	return false
}

func (f *fakeAdapter) Resolve(_ context.Context, _ string, _ site.ResolveOptions) ([]*site.Media, error) {
	if f.err != nil {
		return nil, f.err
	}
	if f.site == nil {
		return nil, nil
	}
	return []*site.Media{f.site}, nil
}

func TestRegistryMatchByOrder(t *testing.T) {
	first := &fakeAdapter{name: "a", hosts: []string{"https://shared"}}
	second := &fakeAdapter{name: "b", hosts: []string{"https://shared", "https://only-b"}}

	r := NewRegistry().Register(first).Register(second)

	got, err := r.Match("https://shared/x")
	if err != nil {
		t.Fatalf("应命中: %v", err)
	}
	if got.Site() != "a" {
		t.Errorf("应按注册顺序取第一个，实际 %q", got.Site())
	}

	got, err = r.Match("https://only-b/x")
	if err != nil || got.Site() != "b" {
		t.Errorf("应命中 b，实际 %v %v", got, err)
	}
}

func TestRegistryUnsupportedURL(t *testing.T) {
	r := NewRegistry()
	_, err := r.Match("https://unknown.example/x")
	if err == nil {
		t.Fatal("未注册站点应报错")
	}
	if !IsCode(err, CodeUnsupportedURL) {
		t.Errorf("应为 unsupported_url，实际 %q", CodeOf(err))
	}
}

func TestRegistryNilAdapterIgnored(t *testing.T) {
	r := NewRegistry().Register(nil)
	if r.Len() != 0 {
		t.Errorf("nil 适配器不应被注册，实际 Len=%d", r.Len())
	}
}

func TestEngineResolve(t *testing.T) {
	m := &site.Media{Site: "a", ID: "id1", Title: "t"}
	e := New(Options{}).Register(&fakeAdapter{name: "a", hosts: []string{"https://a"}, site: m})

	got, err := e.Resolve(context.Background(), "https://a/v/1", site.ResolveOptions{})
	if err != nil {
		t.Fatalf("Resolve 失败: %v", err)
	}
	if len(got) != 1 || got[0].ID != "id1" {
		t.Fatalf("Resolve 结果错误: %+v", got)
	}
}

func TestEngineResolveEmptyIsNotFound(t *testing.T) {
	e := New(Options{}).Register(&fakeAdapter{name: "a", hosts: []string{"https://a"}})

	_, err := e.Resolve(context.Background(), "https://a/v/1", site.ResolveOptions{})
	if !IsCode(err, CodeNotFound) {
		t.Errorf("空结果应为 not_found，实际 %q", CodeOf(err))
	}
}

func TestEngineResolveWrapsBareError(t *testing.T) {
	// 适配器返回未分类错误时，引擎应包装成 upstream_changed 并补上站点。
	boom := errors.New("unexpected html")
	e := New(Options{}).Register(&fakeAdapter{name: "a", hosts: []string{"https://a"}, err: boom})

	_, err := e.Resolve(context.Background(), "https://a/v/1", site.ResolveOptions{})
	if !IsCode(err, CodeUpstreamChanged) {
		t.Errorf("裸错误应为 upstream_changed，实际 %q", CodeOf(err))
	}
	var ee *Error
	if !errors.As(err, &ee) || ee.Site != "a" {
		t.Errorf("应补上 Site=a，实际 %+v", ee)
	}
	if !errors.Is(err, boom) {
		t.Error("底层错误应可 Unwrap")
	}
}

func TestEngineStreamsRequiresProvider(t *testing.T) {
	// fakeAdapter 只实现 Adapter，不实现 StreamProvider。
	e := New(Options{}).Register(&fakeAdapter{name: "a", hosts: []string{"https://a"}})
	_, err := e.Streams(context.Background(), &site.Media{Site: "a"}, site.Selection{})
	if !IsCode(err, CodeUnsupportedURL) {
		t.Errorf("缺少直链能力应为 unsupported_url，实际 %q", CodeOf(err))
	}
}

func TestErrorRetryableDefaults(t *testing.T) {
	cases := map[Code]bool{
		CodeRateLimited:     true,
		CodeUpstreamChanged: true,
		CodeNetwork:         true,
		CodeNotFound:        false,
		CodeAuthRequired:    false,
		CodeCanceled:        false,
	}
	for code, want := range cases {
		if got := NewError(code, StageResolve, "x").Retryable; got != want {
			t.Errorf("%s: Retryable want %v, got %v", code, want, got)
		}
	}
}

func TestErrorWithRetryAfterForcesRetryable(t *testing.T) {
	e := NewError(CodeNotFound, StageTransfer, "x").WithRetryAfter(90 * time.Second)
	if !e.Retryable {
		t.Error("WithRetryAfter 应置 Retryable")
	}
	if e.RetryAfter != 90*time.Second {
		t.Errorf("RetryAfter 未写入: %v", e.RetryAfter)
	}
}

// streamAdapter 在 fakeAdapter 之上补 StreamProvider，用于走完整下载链路。
type streamAdapter struct {
	*fakeAdapter
	set *site.StreamSet
}

func (s *streamAdapter) Streams(context.Context, *site.Media, site.Selection) (*site.StreamSet, error) {
	return s.set, nil
}

func TestDownloadEventsUseStreamKind(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, "payload")
	}))
	defer srv.Close()

	for _, kind := range []string{"video", "image", "audio"} {
		t.Run(kind, func(t *testing.T) {
			m := &site.Media{
				Site: "a", ID: "id1", Title: "标题",
				Parts: []site.Part{{Index: 1, Title: "标题"}},
			}
			a := &streamAdapter{
				fakeAdapter: &fakeAdapter{name: "a", hosts: []string{"https://a"}, site: m},
				set: &site.StreamSet{Videos: []site.Stream{{
					URL: srv.URL, Codec: "avc1", Container: "mp4", Kind: kind,
				}}},
			}
			e := New(Options{}).Register(a)
			var events []Event
			out := t.TempDir()
			res, err := e.Download(context.Background(), Request{
				URL: "https://a/v/1", OutputDir: out,
			}, func(ev Event) { events = append(events, ev) })
			if err != nil {
				t.Fatalf("Download 失败: %v", err)
			}
			if len(res.Outputs) != 1 || res.Outputs[0].Kind != kind {
				t.Fatalf("产物 Kind 不符: %+v", res.Outputs)
			}
			st, err := os.Stat(filepath.Join(out, "a", "标题.mp4"))
			if err != nil || st.Size() != int64(len("payload")) {
				t.Errorf("文件未正确落盘: %v %+v", err, st)
			}
			seen := map[string]bool{}
			for _, ev := range events {
				if ev.Kind != kind {
					t.Errorf("事件 %s 的 Kind=%q，期望 %q", ev.Event, ev.Kind, kind)
				}
				seen[ev.Event] = true
			}
			for _, name := range []string{"start", "progress", "done"} {
				if !seen[name] {
					t.Errorf("缺少 %s 事件", name)
				}
			}
		})
	}
}

// perPartAdapter 允许按 PartIndex 返回不同码流（或失败），用于验证附属内容失败语义。
type perPartAdapter struct {
	*fakeAdapter
	streams func(partIndex int) (*site.StreamSet, error)
}

func (p *perPartAdapter) Streams(_ context.Context, _ *site.Media, sel site.Selection) (*site.StreamSet, error) {
	return p.streams(sel.PartIndex)
}

func TestOptionalPartFailureBecomesWarning(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/broken" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = fmt.Fprint(w, "still")
	}))
	defer srv.Close()

	newAdapter := func() *perPartAdapter {
		m := &site.Media{
			Site: "a", ID: "id1", Title: "标题",
			Parts: []site.Part{
				{Index: 1, Title: "图片 #1"},
				{Index: 2, Title: "图片 #1 · 实况", Optional: true},
			},
		}
		return &perPartAdapter{
			fakeAdapter: &fakeAdapter{name: "a", hosts: []string{"https://a"}, site: m},
			streams: func(idx int) (*site.StreamSet, error) {
				url := srv.URL + "/ok"
				if idx == 2 {
					url = srv.URL + "/broken"
				}
				kind := "image"
				container := "jpg"
				if idx == 2 {
					kind, container = "live", "mp4"
				}
				return &site.StreamSet{Videos: []site.Stream{{
					URL: url, Kind: kind, Container: container,
				}}}, nil
			},
		}
	}

	// 实况视频失败、静态图成功：整体仍算成功，失败只进 Warnings。
	e := New(Options{}).Register(newAdapter())
	res, err := e.Download(context.Background(), Request{URL: "https://a/v/1", OutputDir: t.TempDir()}, nil)
	if err != nil {
		t.Fatalf("附属内容失败不应让任务失败: %v", err)
	}
	if res.State != StateSucceeded || len(res.Outputs) != 1 || len(res.Warnings) != 1 {
		t.Fatalf("应成功且只有 1 个产出 + 1 条 warning: state=%s outputs=%d warnings=%v",
			res.State, len(res.Outputs), res.Warnings)
	}
	if res.Outputs[0].Kind != "image" {
		t.Errorf("产出应为静态图: %+v", res.Outputs[0])
	}

	// 主产物也失败：仍是失败，Warnings 里保留两条失败信息。
	failing := newAdapter()
	okStreams := failing.streams
	failing.streams = func(idx int) (*site.StreamSet, error) {
		if idx == 1 {
			return &site.StreamSet{Videos: []site.Stream{{
				URL: srv.URL + "/broken", Kind: "image", Container: "jpg",
			}}}, nil
		}
		return okStreams(idx)
	}
	e2 := New(Options{}).Register(failing)
	res2, err2 := e2.Download(context.Background(), Request{URL: "https://a/v/1", OutputDir: t.TempDir()}, nil)
	if err2 == nil || res2.State != StateFailed {
		t.Fatalf("主产物失败应报 failed: err=%v state=%s", err2, res2.State)
	}
	if len(res2.Warnings) != 2 {
		t.Errorf("应保留两条失败信息，实际 %v", res2.Warnings)
	}
}

func TestErrorIsMatchesByCode(t *testing.T) {
	err := WrapError(CodeNetwork, StageTransfer, errors.New("dial tcp: timeout"), "下载失败")
	if !errors.Is(err, &Error{Code: CodeNetwork}) {
		t.Error("errors.Is 应按 Code 命中")
	}
	if errors.Is(err, &Error{Code: CodeNotFound}) {
		t.Error("不同 Code 不应命中")
	}
	if err.Error() == "" {
		t.Error("Error() 不应为空")
	}
}
