//go:build integration

// Package smoke 是站点可用性的探针：只做解析与取流，不落盘。
//
// 它与普通单元测试分开（build tag = integration），因为它打真实网络：
// 普通 CI 必须保持离线可重复，而这里要的恰恰是「站点有没有改版」。
// 由 .github/workflows/smoke.yml 每日跑一次，失败即开 issue。
package smoke

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/Felix2yu/liuying-engine/api"
	"github.com/Felix2yu/liuying-engine/c"
	"github.com/Felix2yu/liuying-engine/engine"
	"github.com/Felix2yu/liuying-engine/site"
	"github.com/Felix2yu/liuying-engine/site/douyin"
	"github.com/Felix2yu/liuying-engine/site/x"
	"github.com/Felix2yu/liuying-engine/site/xiaohongshu"
)

// 默认用长期稳定的公开内容；可用环境变量覆盖（例如换成自己的测试稿）。
const (
	defaultBilibili = "https://www.bilibili.com/video/BV1GJ411x7h7"
	// 用户验证过的视频推文：同时探 syndication 端点与 variants 结构；过期时用 SMOKE_X_URL 覆盖。
	defaultX = "https://x.com/marypeters7615/status/2125559167767199885?a=_fvNfoTHHiRG6F7BJvo&s=46"
	// 对照推文：jack 首条永久纯文字推文。端点可达时 Resolve 必返 not_found
	//（无视频可下），用于区分「仅样本不可见」与「端点整体拒绝匿名取数」。
	controlX = "https://x.com/jack/status/20"
	// 用户验证过的正文页直链（短链路径由离线单测覆盖）；token 过期时用 SMOKE_XHS_URL 覆盖。
	defaultXHS = "https://www.xiaohongshu.com/explore/6b06d8f2000000002b006721" +
		"?xsec_token=CBt9QfeBEeel3ucFVeAuQAAvyXXhYBdVNOgscQ3BNbreI=&xsec_source=app_share"
	// 抖音样本只探「壳是否仍然没有直链」；过期时用 SMOKE_DOUYIN_URL 覆盖。
	defaultDouyin = "6.64 复制打开抖音 https://v.douyin.com/fy9rPadJ1SU/ :9pm"
)

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// skipIfEnvironmentBlocked 在「不是站点改版」的失败上跳过。
//
// 出口 IP 被风控、地区限制（例如 GitHub 托管的 runner 在海外）、网络不可达、
// 需要登录态——这些都无法用来判断适配器的解析结构是否失效，记为跳过才不会
// 把每日探针变成噪声。真正的结构变化仍会以 upstream_changed 失败。
func skipIfEnvironmentBlocked(t *testing.T, err error) {
	t.Helper()
	reason := ""
	if se, ok := site.AsResolveError(err); ok {
		switch se.Code {
		case site.ErrNetwork:
			reason = "网络不可达"
		case site.ErrRateLimited:
			reason = "被风控/限流"
		case site.ErrGeoBlocked:
			reason = "地区限制"
		case site.ErrAuthRequired, site.ErrAuthExpired:
			reason = "需要登录态"
		}
	}
	switch engine.CodeOf(err) {
	case engine.CodeNetwork:
		reason = "网络不可达"
	case engine.CodeRateLimited:
		reason = "被风控/限流"
	case engine.CodeGeoBlocked:
		reason = "地区限制"
	case engine.CodeAuthRequired, engine.CodeAuthExpired:
		reason = "需要登录态"
	}
	if reason != "" {
		t.Skipf("%s，无法据此判断站点改版：%v", reason, err)
	}
}

func TestMain(m *testing.M) {
	// 让遗留的 bilibili 路径拿到一份确定的默认配置。
	c.Parse(nil)
	c.O = os.TempDir()
	os.Exit(m.Run())
}

// TestBilibiliResolveAndStream 验证：能解析视频、能选到码流。
// 这一步覆盖 WBI 签名、view 接口与 DASH 选流三处最容易因改版失效的地方。
func TestBilibiliResolveAndStream(t *testing.T) {
	url := envOr("SMOKE_BILIBILI_URL", defaultBilibili)

	bv, page, err := api.ParseInput(url)
	if err != nil {
		t.Fatalf("解析输入失败: %v", err)
	}
	video, err := api.VideoFromBV(bv)
	if err != nil {
		skipIfEnvironmentBlocked(t, err)
		if e, ok := site.AsResolveError(err); ok && e.Code == site.ErrNotFound {
			t.Skipf("样本视频已不可用，换一个 SMOKE_BILIBILI_URL：%v", err)
		}
		t.Fatalf("取视频详情失败（view 接口或 WBI 可能已变）: %v", err)
	}
	if video.Title == "" {
		t.Error("详情里没有标题")
	}
	target, err := api.VideoForPage(video, page)
	if err != nil {
		t.Fatalf("定位分 P 失败: %v", err)
	}
	stream, err := api.GetStream(target)
	if err != nil {
		t.Fatalf("选流失败（DASH 结构可能已变）: %v", err)
	}
	if stream.V == "" && stream.A == "" {
		t.Fatal("选流结果里没有可用地址")
	}
	t.Logf("%s | 视频流=%v 音频流=%v", video.Title, stream.V != "", stream.A != "")
}

// TestXEndpointAlive 验证 syndication 端点仍可访问且信封结构未变。
//
// 能解析出码流（或确认内容无视频）即说明端点与信封可用；如果连这个都挂了，
// 说明 X 改了取数方式（需要改用 GraphQL）。
func TestXEndpointAlive(t *testing.T) {
	url := envOr("SMOKE_X_URL", defaultX)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	eng := engine.New(engine.Options{}).Register(x.NewAdapter())
	media, err := eng.Resolve(ctx, url, site.ResolveOptions{})
	if err != nil {
		code := engine.CodeOf(err)
		switch code {
		case engine.CodeNotFound:
			// 纯文字/无视频，端点本身是好的。
			t.Logf("端点可用，该内容没有视频：%v", err)
			return
		case engine.CodeUpstreamChanged:
			t.Fatalf("端点或信封结构已变（%s）：%v", code, err)
		case engine.CodeNetwork:
			// 网络不可达无法区分「站点改版」与「这台机器到不了 X」，
			// 直接失败会把每日探针变成噪声；记为跳过并保留日志。
			t.Skipf("网络不可达，无法据此判断站点改版：%v", err)
		case engine.CodeAuthRequired, engine.CodeAuthExpired:
			// auth_required 有两种含义：仅样本不可见（已删/受限），或端点
			// 整体拒绝匿名取数（取数路径失效）。用对照推文区分——后者正是
			// 探针要报的真信号，所以这里不能像 skipIfEnvironmentBlocked
			// 那样一概记为跳过。
			controlErr := err
			if url != controlX {
				// 独立超时：样本请求可能已耗尽共享预算，避免对照误判为网络错误。
				cctx, ccancel := context.WithTimeout(context.Background(), 15*time.Second)
				_, controlErr = eng.Resolve(cctx, controlX, site.ResolveOptions{})
				ccancel()
			}
			ccode := engine.CodeOf(controlErr)
			switch {
			case controlErr == nil || ccode == engine.CodeNotFound:
				t.Skipf("样本推文不可见（可能已删/受限），换 SMOKE_X_URL：%v", err)
			case ccode == engine.CodeAuthRequired || ccode == engine.CodeAuthExpired:
				t.Fatalf("端点拒绝匿名取数（对照推文也不可见），X 可能已关闭 syndication 公开访问，需要更换取数方式：%v", err)
			default:
				t.Fatalf("样本不可见且对照探针异常，无法归因：样本=%v 对照=%v", err, controlErr)
			}
		default:
			t.Fatalf("解析失败（%s）：%v", code, err)
		}
	}
	if len(media) == 0 {
		t.Fatal("解析成功但没有媒体")
	}

	set, err := eng.Streams(ctx, media[0], site.Selection{})
	if err != nil {
		t.Fatalf("取流失败（variants 结构可能已变）: %v", err)
	}
	if len(set.Videos) == 0 {
		t.Fatal("没有可用视频流")
	}
	t.Logf("%s | 码流 %d 条，首条 HLS=%v", media[0].Title, len(set.Videos), set.Videos[0].HLS)
}

// TestXiaohongshuResolveAndStream 验证短链展开、__INITIAL_STATE__ 提取和 h264 直链。
func TestXiaohongshuResolveAndStream(t *testing.T) {
	raw := envOr("SMOKE_XHS_URL", defaultXHS)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	eng := engine.New(engine.Options{}).Register(xiaohongshu.NewAdapter())
	media, err := eng.Resolve(ctx, raw, site.ResolveOptions{})
	if err != nil {
		skipIfEnvironmentBlocked(t, err)
		switch engine.CodeOf(err) {
		case engine.CodeUpstreamChanged:
			t.Fatalf("小红书首屏结构或短链已变：%v", err)
		default:
			t.Fatalf("解析失败（%s）：%v", engine.CodeOf(err), err)
		}
	}
	if len(media) == 0 || media[0].ID == "" {
		t.Fatal("解析结果里没有笔记")
	}
	set, err := eng.Streams(ctx, media[0], site.Selection{})
	if err != nil {
		t.Fatalf("取流失败（h264 结构可能已变）：%v", err)
	}
	if len(set.Videos) == 0 {
		t.Fatal("没有可用视频流")
	}
	t.Logf("%s | %s | 码流 %d 条，首条=%s", media[0].ID, media[0].Title, len(set.Videos), set.Videos[0].URL[:min(len(set.Videos[0].URL), 80)])
}

// TestDouyinResolveAndStream 验证 ttwid 会话二次请求能取到 videoInfoRes 里的直链。
func TestDouyinResolveAndStream(t *testing.T) {
	raw := envOr("SMOKE_DOUYIN_URL", defaultDouyin)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	eng := engine.New(engine.Options{}).Register(douyin.NewAdapter())
	// 刚下过大文件时抖音会短暂限流，给两次机会；两次都失败才算结构有问题。
	var media []*site.Media
	var err error
	for attempt := 1; attempt <= 2; attempt++ {
		media, err = eng.Resolve(ctx, raw, site.ResolveOptions{})
		if err == nil {
			break
		}
		if attempt == 2 {
			skipIfEnvironmentBlocked(t, err)
			t.Fatalf("解析失败（%s）：%v", engine.CodeOf(err), err)
		}
	}
	if len(media) == 0 || media[0].ID == "" {
		t.Fatal("解析结果里没有作品")
	}
	set, err := eng.Streams(ctx, media[0], site.Selection{})
	if err != nil {
		t.Fatalf("取流失败（play_addr 结构可能已变）：%v", err)
	}
	if len(set.Videos) == 0 {
		t.Fatal("没有可用视频流")
	}
	t.Logf("%s | %s | 码流 %d 条，首条=%s", media[0].ID, media[0].Title, len(set.Videos), set.Videos[0].URL[:min(len(set.Videos[0].URL), 80)])
}
