package ssr

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestExtractObjectBasic(t *testing.T) {
	html := []byte(`<html><script>window.__INITIAL_STATE__={"note":{"id":"a"}}</script></html>`)
	raw, err := ExtractObject(html, "window.__INITIAL_STATE__")
	if err != nil {
		t.Fatalf("提取失败: %v", err)
	}
	if string(raw) != `{"note":{"id":"a"}}` {
		t.Errorf("raw = %s", raw)
	}
}

func TestExtractObjectWithSpacing(t *testing.T) {
	html := []byte(`<script>window._ROUTER_DATA = { "a" : 1 };</script>`)
	raw, err := ExtractObject(html, "window._ROUTER_DATA")
	if err != nil {
		t.Fatalf("提取失败: %v", err)
	}
	if string(raw) != `{ "a" : 1 }` {
		t.Errorf("raw = %s", raw)
	}
}

func TestExtractObjectBracesInsideStrings(t *testing.T) {
	// 这是正则方案必然踩的坑：字符串里的花括号不能被计数。
	html := []byte(`<script>window.X={"text":"a}{b","nested":{"k":"}}"}}</script>`)
	raw, err := ExtractObject(html, "window.X")
	if err != nil {
		t.Fatalf("提取失败: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("提取结果不是合法 JSON: %v (%s)", err, raw)
	}
	if got["text"] != "a}{b" {
		t.Errorf("text = %v", got["text"])
	}
}

func TestExtractObjectEscapedQuote(t *testing.T) {
	html := []byte(`<script>window.X={"text":"he said \"hi\" }"}</script>`)
	raw, err := ExtractObject(html, "window.X")
	if err != nil {
		t.Fatalf("提取失败: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("非法 JSON: %v (%s)", err, raw)
	}
	if got["text"] != `he said "hi" }` {
		t.Errorf("text = %v", got["text"])
	}
}

func TestExtractArray(t *testing.T) {
	html := []byte(`<script>window.X=[{"a":1},{"b":[2,3]}]</script>`)
	raw, err := ExtractObject(html, "window.X")
	if err != nil {
		t.Fatalf("提取失败: %v", err)
	}
	if string(raw) != `[{"a":1},{"b":[2,3]}]` {
		t.Errorf("raw = %s", raw)
	}
}

func TestExtractObjectMissingMarker(t *testing.T) {
	if _, err := ExtractObject([]byte("<html></html>"), "window.NOPE"); err == nil {
		t.Fatal("缺少 marker 应报错")
	}
}

func TestExtractObjectUnclosed(t *testing.T) {
	html := []byte(`<script>window.X={"a":{"b":1}</script>`)
	if _, err := ExtractObject(html, "window.X"); err == nil {
		t.Fatal("括号不闭合应报错")
	}
}

func TestExtractObjectEmptyMarker(t *testing.T) {
	if _, err := ExtractObject([]byte("x"), ""); err == nil {
		t.Fatal("空 marker 应报错")
	}
}

func TestSanitizeUndefined(t *testing.T) {
	raw := []byte(`{"a":undefined,"b":[1,undefined],"c":"undefined","d":undefinedValue}`)
	got := string(SanitizeUndefined(raw))
	// 只替换独立的 undefined 词：字符串内与 undefinedValue 这类标识符保持原样。
	want := `{"a":null,"b":[1,null],"c":"undefined","d":undefinedValue}`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestSanitizeUndefinedMakesParseable(t *testing.T) {
	// 不含其他 JS 标识符的样本，替换后必须能被 encoding/json 解析。
	raw := []byte(`{"a":undefined,"b":[1,undefined],"c":"undefined"}`)
	var v any
	if err := json.Unmarshal(SanitizeUndefined(raw), &v); err != nil {
		t.Errorf("替换结果不可解析: %v", err)
	}
}

func TestSanitizeUndefinedKeepsStringContent(t *testing.T) {
	raw := []byte(`{"k":"a undefined b"}`)
	if got := string(SanitizeUndefined(raw)); got != string(raw) {
		t.Errorf("字符串内的 undefined 不应被替换: %s", got)
	}
}

func TestSanitizeJSLiterals(t *testing.T) {
	// 小红书首屏会直接序列化 JS 对象：new Set([])、new Map(...) 等不是合法 JSON。
	raw := []byte(`{"pending":new Set([]),"tags":new Set(["a","b"]),"nested":new Set([1,undefined]),` +
		`"meta":new Map([["k",1]]),"at":new Date("2026-12-15"),"n":NaN,"inf":Infinity,"neg":-Infinity,` +
		`"str":"new Set([]) undefined","other":new Error("x")}`)
	got := SanitizeJS(raw)
	var v map[string]any
	if err := json.Unmarshal(got, &v); err != nil {
		t.Fatalf("清理结果不可解析: %v\n%s", err, got)
	}
	if arr, ok := v["pending"].([]any); !ok || len(arr) != 0 {
		t.Errorf("pending 应为空数组，实际 %#v", v["pending"])
	}
	if arr, ok := v["tags"].([]any); !ok || len(arr) != 2 || arr[0] != "a" || arr[1] != "b" {
		t.Errorf("tags 应保留为数组，实际 %#v", v["tags"])
	}
	if arr, ok := v["nested"].([]any); !ok || len(arr) != 2 || arr[1] != nil {
		t.Errorf("嵌套 undefined 应替换为 null，实际 %#v", v["nested"])
	}
	if _, ok := v["meta"].(map[string]any); !ok {
		t.Errorf("Map 应替换为空对象，实际 %#v", v["meta"])
	}
	for _, k := range []string{"at", "n", "inf", "neg", "other"} {
		if v[k] != nil {
			t.Errorf("%s 应为 null，实际 %#v", k, v[k])
		}
	}
	if v["str"] != "new Set([]) undefined" {
		t.Errorf("字符串内容被误改: %#v", v["str"])
	}
}

func TestSanitizeConstructorWithNestedParensAndQuotes(t *testing.T) {
	raw := []byte(`{"a":new Set([["("], ")"]),"b":new Set(notAnArray)}`)
	got := SanitizeJS(raw)
	var v map[string]any
	if err := json.Unmarshal(got, &v); err != nil {
		t.Fatalf("清理结果不可解析: %v\n%s", err, got)
	}
	if arr, ok := v["a"].([]any); !ok || len(arr) != 2 {
		t.Errorf("a 应为数组，实际 %#v", v["a"])
	}
	if arr, ok := v["b"].([]any); !ok || len(arr) != 0 {
		t.Errorf("非数组参数的 Set 应替换为 []，实际 %#v", v["b"])
	}
}

func TestRealWorldInitialState(t *testing.T) {
	// 小红书式样本：undefined 存在、字符串里带花括号、数值为浮点。
	html := []byte(`<!doctype html><html><body><script>window.__INITIAL_STATE__={"noteDetailMap":{"abc":{"note":{"noteId":"abc","desc":"标题}{","video":undefined,"imageList":[{"url":"http://x/1.jpg"}]}}}};(function(){})()</script></body></html>`)
	raw, err := ExtractObject(html, "window.__INITIAL_STATE__")
	if err != nil {
		t.Fatalf("提取失败: %v", err)
	}
	clean := SanitizeUndefined(raw)
	var state struct {
		NoteDetailMap map[string]struct {
			Note struct {
				NoteID    string `json:"noteId"`
				Desc      string `json:"desc"`
				ImageList []struct {
					URL string `json:"url"`
				} `json:"imageList"`
			} `json:"note"`
		} `json:"noteDetailMap"`
	}
	if err := json.Unmarshal(clean, &state); err != nil {
		t.Fatalf("解析失败: %v (%s)", err, clean)
	}
	note := state.NoteDetailMap["abc"].Note
	if note.NoteID != "abc" || note.Desc != "标题}{" {
		t.Errorf("字段解析错误: %+v", note)
	}
	if len(note.ImageList) != 1 || !strings.HasSuffix(note.ImageList[0].URL, "/1.jpg") {
		t.Errorf("图片列表解析错误: %+v", note.ImageList)
	}
}
