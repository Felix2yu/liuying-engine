// Package ssr 从 HTML 里抠出服务端注入的 JSON。
//
// 背景：不少站点把首屏数据塞进 <script> 里的 `window.__INITIAL_STATE__ = {...}`
// 或 `window._ROUTER_DATA = {...}`。这类数据不需要签名，是最省事的取数路径。
//
// 关键点：**不能用正则 + 非贪婪匹配**。JSON 里有嵌套对象和字符串，遇到第一个 `}`
// 就停会截断；字符串里的花括号与转义引号也会把括号计数带偏。必须做真正的扫描。
package ssr

import (
	"bytes"
	"fmt"
)

// ExtractObject 找出 marker 之后第一个 JSON 对象/数组并返回其原始字节。
//
// marker 例：`window.__INITIAL_STATE__`、`window._ROUTER_DATA`。
// 允许 marker 与值之间有空白、等号或冒号（不同站点写法不一）。
func ExtractObject(html []byte, marker string) ([]byte, error) {
	if marker == "" {
		return nil, fmt.Errorf("marker 为空")
	}
	idx := bytes.Index(html, []byte(marker))
	if idx < 0 {
		return nil, fmt.Errorf("页面里找不到 %s（站点结构可能已改版）", marker)
	}
	start := -1
	for i := idx + len(marker); i < len(html); i++ {
		switch html[i] {
		case '{', '[':
			start = i
		case ' ', '\t', '\r', '\n', '=', ':', '(', '"', '\'':
			continue
		default:
			// 遇到其他字符说明 marker 后面不是 JSON（例如 marker 出现在注释里）。
			// 继续往后找下一个，避免整页失败。
			next := bytes.Index(html[i:], []byte(marker))
			if next < 0 {
				return nil, fmt.Errorf("%s 之后没有 JSON 数据", marker)
			}
			return ExtractObject(html[i+next:], marker)
		}
		if start >= 0 {
			break
		}
	}
	if start < 0 {
		return nil, fmt.Errorf("%s 之后没有 JSON 数据", marker)
	}

	end, err := matchBracket(html, start)
	if err != nil {
		return nil, err
	}
	return html[start:end], nil
}

// matchBracket 从 start 处的 { 或 [ 开始，返回与之配对的右括号之后的位置。
// 正确处理字符串、转义与嵌套。
func matchBracket(b []byte, start int) (int, error) {
	open := b[start]
	var close byte
	switch open {
	case '{':
		close = '}'
	case '[':
		close = ']'
	default:
		return 0, fmt.Errorf("起始位置不是括号")
	}

	depth := 0
	inString := false
	escaped := false
	for i := start; i < len(b); i++ {
		c := b[i]
		if inString {
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
			continue
		}
		switch c {
		case '"':
			inString = true
		case open:
			depth++
		case close:
			depth--
			if depth == 0 {
				return i + 1, nil
			}
		}
	}
	return 0, fmt.Errorf("JSON 括号不闭合（可能被截断）")
}

// SanitizeJS 把字符串外部的 JS 字面量清理成合法 JSON。
//
// 小红书的 __INITIAL_STATE__ 会直接序列化 JS 对象，除了裸 undefined 外，
// 还会出现 `new Set([])`、`new Map(...)`、`new Date(...)` 这类构造器调用。
// 直接喂给 encoding/json 会报「invalid character 'e' in literal null」之类的错，
// 这里统一替换为语义接近的 JSON 值：
//   - undefined / NaN / Infinity -> null
//   - new Set([...]) -> 数组字面量（其余 Set/WeakSet -> []）
//   - new Map(...) / 其他构造器 -> {} / null
//
// 只处理字符串外部，字符串里的内容原样保留。
func SanitizeJS(raw []byte) []byte {
	out := make([]byte, 0, len(raw))
	inString := false
	escaped := false
scan:
	for i := 0; i < len(raw); {
		c := raw[i]
		if inString {
			out = append(out, c)
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
			i++
			continue
		}
		if c == '"' {
			inString = true
			out = append(out, c)
			i++
			continue
		}
		for _, lit := range jsNullLiterals {
			if c == lit[0] && bytes.HasPrefix(raw[i:], []byte(lit)) && wordBoundaryAt(raw, i, len(lit)) {
				out = append(out, "null"...)
				i += len(lit)
				continue scan
			}
		}
		if c == '-' && bytes.HasPrefix(raw[i:], []byte("-Infinity")) && wordBoundaryAt(raw, i, len("-Infinity")) {
			out = append(out, "null"...)
			i += len("-Infinity")
			continue
		}
		if c == 'n' && bytes.HasPrefix(raw[i:], []byte("new")) && wordBoundaryAt(raw, i, len("new")) {
			if repl, next, ok := sanitizeConstructor(raw, i); ok {
				out = append(out, repl...)
				i = next
				continue
			}
		}
		out = append(out, c)
		i++
	}
	return out
}

// jsNullLiterals 是 JS 里合法、但 JSON 不认的裸值，统一替换为 null。
var jsNullLiterals = []string{"undefined", "NaN", "Infinity"}

// sanitizeConstructor 处理 `new Set([...])` 一类的构造器字面量。
// 返回替换文本、构造调用之后的位置，以及是否命中成对括号。
func sanitizeConstructor(raw []byte, start int) ([]byte, int, bool) {
	j := start + len("new")
	for j < len(raw) && isSpace(raw[j]) {
		j++
	}
	nameStart := j
	for j < len(raw) && isIdent(raw[j]) {
		j++
	}
	if nameStart == j {
		return nil, 0, false
	}
	name := string(raw[nameStart:j])
	for j < len(raw) && isSpace(raw[j]) {
		j++
	}
	if j >= len(raw) || raw[j] != '(' {
		return nil, 0, false
	}
	close, ok := matchParen(raw, j)
	if !ok {
		return nil, 0, false
	}
	args := SanitizeJS(raw[j+1 : close])
	switch name {
	case "Set", "WeakSet":
		trimmed := bytes.TrimSpace(args)
		if len(trimmed) > 0 && trimmed[0] == '[' {
			if end, err := matchBracket(trimmed, 0); err == nil && end == len(trimmed) {
				return trimmed, close + 1, true
			}
		}
		return []byte("[]"), close + 1, true
	case "Map", "WeakMap":
		return []byte("{}"), close + 1, true
	default:
		return []byte("null"), close + 1, true
	}
}

// matchParen 从 open 处的 `(` 开始，返回配对 `)` 的下标。
// 支持嵌套括号以及单/双引号、模板字符串内的括号。
func matchParen(raw []byte, open int) (int, bool) {
	if open >= len(raw) || raw[open] != '(' {
		return 0, false
	}
	depth := 0
	var quote byte
	escaped := false
	for i := open; i < len(raw); i++ {
		c := raw[i]
		if quote != 0 {
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == quote:
				quote = 0
			}
			continue
		}
		switch c {
		case '"', '\'', '`':
			quote = c
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return i, true
			}
		}
	}
	return 0, false
}

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\r' || c == '\n'
}

// SanitizeUndefined 兼容旧调用方：把字符串外部的裸 undefined 换成 null。
func SanitizeUndefined(raw []byte) []byte { return SanitizeJS(raw) }

// wordBoundaryAt 判断 raw[i:i+n] 是否是独立单词（前后不是标识符字符）。
// 比如 `undefined` 不应命中 `undefinedValue`，`new` 不应命中 `newer`。
func wordBoundaryAt(raw []byte, i, n int) bool {
	if i > 0 && isIdent(raw[i-1]) {
		return false
	}
	end := i + n
	if end < len(raw) && isIdent(raw[end]) {
		return false
	}
	return true
}

func isIdent(c byte) bool {
	return c == '_' || c == '$' ||
		(c >= '0' && c <= '9') ||
		(c >= 'a' && c <= 'z') ||
		(c >= 'A' && c <= 'Z')
}
