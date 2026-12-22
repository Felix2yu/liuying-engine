package bilibili

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/Felix2yu/liuying-engine/c"
)

func TestDownloadOnceCompleteFile416(t *testing.T) {
	c.Defaults()
	c.Ctx = nil
	c.ProgressJSON = false

	payload := []byte("complete-file-content")
	dir := t.TempDir()
	path := filepath.Join(dir, "v.mp4")
	if err := os.WriteFile(path, payload, 0o644); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", len(payload)))
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		t.Errorf("完整文件不应重新下载")
	}))
	defer srv.Close()

	if err := downloadOnce(srv.URL, path); err != nil {
		t.Fatalf("本地已完整时应视为成功，实际: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(payload) {
		t.Fatalf("文件被改动: %q", got)
	}
}

func TestDownloadOnce416WithPartialFileRedownloads(t *testing.T) {
	c.Defaults()
	c.Ctx = nil
	c.ProgressJSON = false

	payload := []byte("complete-file")
	dir := t.TempDir()
	path := filepath.Join(dir, "v.mp4")
	if err := os.WriteFile(path, []byte("par"), 0o644); err != nil {
		t.Fatal(err)
	}
	ranged, plain := 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			ranged++
			w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", len(payload)))
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		plain++
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	if err := downloadOnce(srv.URL, path); err != nil {
		t.Fatalf("416 后应从重下载，实际: %v", err)
	}
	// 先按断点发一次 Range，清空残件后再用 Range 试一次，仍被拒才回退无 Range。
	if ranged != 2 || plain != 1 {
		t.Fatalf("应发出 2 次 Range 与 1 次普通请求，实际 ranged=%d plain=%d", ranged, plain)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(payload) {
		t.Fatalf("重下内容不对: %q", got)
	}
}

// TestDownloadOnceBoundedRangeChunks 验证下载始终使用带精确上下界的 Range、
// 单块不超过分块大小，并且能从本地残件断点续传。
func TestDownloadOnceBoundedRangeChunks(t *testing.T) {
	c.Defaults()
	c.Ctx = nil
	c.ProgressJSON = false

	oldChunk := downloadChunkSize
	downloadChunkSize = 100
	defer func() { downloadChunkSize = oldChunk }()

	payload := make([]byte, 350)
	for i := range payload {
		payload[i] = byte(i)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "v.mp4")
	// 预置前 120 字节残件，下载应从 120 开始续传。
	if err := os.WriteFile(path, payload[:120], 0o644); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var ranges []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rangeHeader := r.Header.Get("Range")
		if rangeHeader == "" {
			t.Errorf("不应发出不带 Range 的请求")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if r.Header.Get("Accept-Encoding") != "identity" {
			t.Errorf("Accept-Encoding = %q, want identity", r.Header.Get("Accept-Encoding"))
		}
		start, end, ok := parseRequestRange(rangeHeader)
		if !ok {
			t.Errorf("Range 必须带精确上下界: %q", rangeHeader)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if end-start+1 > 100 {
			t.Errorf("单块超过分块大小: %q", rangeHeader)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if start >= int64(len(payload)) {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", len(payload)))
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		if end >= int64(len(payload)) {
			end = int64(len(payload)) - 1
		}
		mu.Lock()
		ranges = append(ranges, fmt.Sprintf("%d-%d", start, end))
		mu.Unlock()
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload[start : end+1])
	}))
	defer srv.Close()

	if err := downloadOnce(srv.URL, path); err != nil {
		t.Fatalf("分块下载失败: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(payload) {
		t.Fatalf("内容不完整或顺序错误: len=%d", len(got))
	}
	mu.Lock()
	gotRanges := append([]string(nil), ranges...)
	mu.Unlock()
	if len(gotRanges) < 3 {
		t.Fatalf("应分为多块下载，实际 ranges=%v", gotRanges)
	}
	if !strings.HasPrefix(gotRanges[0], "120-") {
		t.Fatalf("应从本地残件 120 处续传，实际首块 %q", gotRanges[0])
	}
	// 各块首尾相接，覆盖到文件末尾。
	prevEnd := int64(119)
	for _, rg := range gotRanges {
		parts := strings.SplitN(rg, "-", 2)
		start, _ := strconv.ParseInt(parts[0], 10, 64)
		end, _ := strconv.ParseInt(parts[1], 10, 64)
		if start != prevEnd+1 {
			t.Fatalf("分块不连续: %v", gotRanges)
		}
		prevEnd = end
	}
	if prevEnd != int64(len(payload))-1 {
		t.Fatalf("未下载到文件末尾: last=%d", prevEnd)
	}
}

// TestDownloadOnceIgnoresRangeFallsBackToFull 验证服务端返回 200（忽略 Range）时从头覆盖写完整文件。
func TestDownloadOnceIgnoresRangeFallsBackToFull(t *testing.T) {
	c.Defaults()
	c.Ctx = nil
	c.ProgressJSON = false

	payload := []byte("full-file-content")
	dir := t.TempDir()
	path := filepath.Join(dir, "v.mp4")
	// 残留错误内容，服务端忽略 Range 时应被完整覆盖。
	if err := os.WriteFile(path, []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") == "" {
			t.Errorf("首请求应带 Range")
		}
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	if err := downloadOnce(srv.URL, path); err != nil {
		t.Fatalf("下载失败: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(payload) {
		t.Fatalf("应被完整覆盖，实际 %q", got)
	}
}

// parseRequestRange 解析 "bytes=START-END"，缺 End 或格式不对返回 false。
func parseRequestRange(header string) (start, end int64, ok bool) {
	s, found := strings.CutPrefix(header, "bytes=")
	if !found {
		return 0, 0, false
	}
	startStr, endStr, found := strings.Cut(s, "-")
	if !found || endStr == "" {
		return 0, 0, false
	}
	start, err1 := strconv.ParseInt(startStr, 10, 64)
	end, err2 := strconv.ParseInt(endStr, 10, 64)
	if err1 != nil || err2 != nil || end < start {
		return 0, 0, false
	}
	return start, end, true
}

func TestContentRangeTotal(t *testing.T) {
	cases := map[string]int64{
		"bytes 100-199/200": 200,
		"bytes */37123456":  37123456,
		"bytes */0":         0,
		"none":              0,
		"":                  0,
	}
	for header, want := range cases {
		if got := contentRangeTotal(header); got != want {
			t.Errorf("%q: got %d, want %d", header, got, want)
		}
	}
}

func TestParseContentRange(t *testing.T) {
	start, end, total, ok := parseContentRange("bytes 100-199/200")
	if !ok || start != 100 || end != 199 || total != 200 {
		t.Fatalf("got %d %d %d %v", start, end, total, ok)
	}
	for _, bad := range []string{
		"",
		"bytes */200",
		"bytes 100-/200",
		"bytes 100-200/200",
		"bytes 100-199/*",
	} {
		if _, _, _, ok := parseContentRange(bad); ok {
			t.Errorf("%q 应解析失败", bad)
		}
	}
}
