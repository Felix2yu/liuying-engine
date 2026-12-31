package bilibili

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	urlpkg "net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

var (
	reBV  = regexp.MustCompile(`BV[0-9A-Za-z]{10}`)
	reAV  = regexp.MustCompile(`(?i)\bav(\d{1,15})\b`)
	reURL = regexp.MustCompile(`https?://[^\s，。、）】"'<>]+`)
	reP   = regexp.MustCompile(`(?i)(?:\?|&)p=(\d{1,3})(?:&|$)`)
	// t.bilibili.com/<纯数字> 是动态短链；路径必须整段是数字，活动页等其它路径不匹配。
	reDynamicPath = regexp.MustCompile(`^/(\d{5,})/?$`)
)

// b23 短链跳转用的客户端：不复用主 client（主 client 会跟随重定向，这里只需要最终 URL）。
var shortClient = &http.Client{
	CheckRedirect: func(req *http.Request, via []*http.Request) error { return nil },
}

// ParseInput 把用户输入（BV 号 / 完整 URL / b23.tv 短链 / t.bilibili.com 动态 / av 号 / 分享口令）
// 解析成 BV 号与起始分 P 页码。短链跟随一次 302；动态走 web-dynamic API（WBI 签名）。
//
// 页码默认 1；`?p=N` 由 URL 显式给出。
func ParseInput(input string) (bv string, page int, err error) {
	page = 1
	s := strings.TrimSpace(input)
	if s == "" {
		return "", 0, fmt.Errorf("空链接")
	}

	// 分享口令里先抠出 URL；没有 URL 时直接在裸文本里找 BV/av。
	if m := reURL.FindString(s); m != "" {
		s = strings.TrimRight(m, ".,;:!?，。；：！？)）]】")
	}

	if u, perr := urlpkg.Parse(s); perr == nil && u.Scheme != "" {
		if p := pageFromURL(u); p > 0 {
			page = p
		}
		// b23.tv 短链：跟随跳转拿到最终 URL。
		if strings.HasSuffix(u.Host, "b23.tv") {
			final, ferr := resolveShortLink(s)
			if ferr != nil {
				return "", 0, ferr
			}
			s = final
			if fu, e := urlpkg.Parse(final); e == nil {
				if p := pageFromURL(fu); p > 0 {
					page = p
				}
			}
		} else if strings.EqualFold(u.Host, "t.bilibili.com") {
			// 动态短链无重定向、页面是 SPA，只能调 API 拿投稿 BV。
			if m := reDynamicPath.FindStringSubmatch(u.Path); len(m) == 2 {
				bv, err = dynamicToBVID(apiCtx(), m[1])
				if err != nil {
					return "", 0, err
				}
				return bv, page, nil
			}
		}
	}

	if bv = reBV.FindString(s); bv != "" {
		return bv, page, nil
	}

	// av 号：需要换 BV。取 URL query 里的 aid，或裸文本里的 av\d+。
	if aid := avID(s); aid != "" {
		bv, err = avToBV(aid)
		if err != nil {
			return "", 0, err
		}
		return bv, page, nil
	}

	return "", 0, fmt.Errorf("无法从输入解析出 BV 号或 av 号: %q", truncate(input, 60))
}

func pageFromURL(u *urlpkg.URL) int {
	if v := u.Query().Get("p"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 1 {
			return n
		}
	}
	// /video/BVxxx/p2 形态
	seg := strings.Split(strings.Trim(u.Path, "/"), "/")
	for i, part := range seg {
		if strings.HasPrefix(part, "p") && i > 0 {
			if n, err := strconv.Atoi(part[1:]); err == nil && n >= 1 {
				return n
			}
		}
	}
	return 0
}

func avID(s string) string {
	if u, err := urlpkg.Parse(s); err == nil && u.Scheme != "" {
		if v := u.Query().Get("aid"); v != "" {
			return v
		}
	}
	if m := reAV.FindStringSubmatch(s); len(m) == 2 {
		return m[1]
	}
	return ""
}

func resolveShortLink(raw string) (string, error) {
	req, err := http.NewRequest(http.MethodGet, raw, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0")
	resp, err := shortClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	final := resp.Request.URL.String()
	if final == "" {
		final = raw
	}
	return final, nil
}

type dynamicDetailResp struct {
	Code int    `json:"code"`
	Msg  string `json:"message"`
	Data struct {
		Item *struct {
			Modules struct {
				ModuleDynamic struct {
					Major struct {
						Type    string `json:"type"`
						Archive struct {
							BVID string `json:"bvid"`
						} `json:"archive"`
					} `json:"major"`
				} `json:"module_dynamic"`
			} `json:"modules"`
			Orig *struct {
				Modules struct {
					ModuleDynamic struct {
						Major struct {
							Archive struct {
								BVID string `json:"bvid"`
							} `json:"archive"`
						} `json:"major"`
					} `json:"module_dynamic"`
				} `json:"modules"`
			} `json:"orig"`
		} `json:"item"`
	} `json:"data"`
}

// dynamicToBVID 把 t.bilibili.com 动态 ID 解析成投稿 BV 号。
// 动态页是 SPA、无 302，只能走 web-dynamic detail（WBI 签名）。
// 该接口对无 buvid 的请求回 -352，所以先经 finger/spi 拿指纹 cookie。
// 非投稿动态（纯文字/图片等）返回明确错误，避免静默丢链接。
func dynamicToBVID(ctx context.Context, id string) (string, error) {
	if err := ensureBuvid(ctx); err != nil {
		// 指纹失败不直接放弃：有些网络路径不带 buvid 也能过，交给下一步判定。
		log.Printf("获取 buvid 失败，继续请求动态详情: %v", err)
	}
	raw := "https://api.bilibili.com/x/polymer/web-dynamic/v1/detail?id=" + urlpkg.QueryEscape(id)
	signed, err := sign(raw)
	if err != nil {
		return "", fmt.Errorf("动态签名失败: %w", err)
	}
	req, err := newAPIRequest(ctx, signed)
	if err != nil {
		return "", err
	}
	req.Header.Set("Referer", "https://www.bilibili.com/")
	req.Header.Set("Origin", "https://www.bilibili.com")
	req.Header.Set("Accept", "application/json, text/plain, */*")
	if buvid := cachedBuvid3(); buvid != "" {
		req.AddCookie(&http.Cookie{Name: "buvid3", Value: buvid})
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("请求动态详情失败: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseBytes))
	if err != nil {
		return "", err
	}
	var parsed dynamicDetailResp
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", fmt.Errorf("动态详情不是合法 JSON: %w", err)
	}
	if parsed.Code != 0 {
		return "", fmt.Errorf("动态详情接口错误 code=%d msg=%s", parsed.Code, parsed.Msg)
	}
	item := parsed.Data.Item
	if item == nil {
		return "", fmt.Errorf("动态 %s 不存在或无内容", id)
	}
	if bv := item.Modules.ModuleDynamic.Major.Archive.BVID; bv != "" {
		return bv, nil
	}
	// 转发动态：视频在 orig 里。
	if item.Orig != nil {
		if bv := item.Orig.Modules.ModuleDynamic.Major.Archive.BVID; bv != "" {
			return bv, nil
		}
	}
	return "", fmt.Errorf("动态 %s 不含投稿视频", id)
}

// buvid 缓存：同一进程内 spi 只打一次。
var (
	buvidMu sync.Mutex
	buvid3  string
)

func cachedBuvid3() string {
	buvidMu.Lock()
	defer buvidMu.Unlock()
	return buvid3
}

// ensureBuvid 调 finger/spi 拿 b_3/b_4（在响应体里，不是 Set-Cookie）并缓存。
func ensureBuvid(ctx context.Context) error {
	buvidMu.Lock()
	if buvid3 != "" {
		buvidMu.Unlock()
		return nil
	}
	buvidMu.Unlock()

	req, err := newAPIRequest(ctx, "https://api.bilibili.com/x/frontend/finger/spi")
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseBytes))
	if err != nil {
		return err
	}
	var spi struct {
		Data struct {
			B3 string `json:"b_3"`
			B4 string `json:"b_4"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &spi); err != nil {
		return err
	}
	if spi.Data.B3 == "" {
		return fmt.Errorf("finger/spi 未返回 buvid")
	}
	buvidMu.Lock()
	buvid3 = spi.Data.B3
	buvidMu.Unlock()
	return nil
}

type avViewResp struct {
	Code int `json:"code"`
	Data struct {
		BVID string `json:"bvid"`
	} `json:"data"`
}

func avToBV(aid string) (string, error) {
	u := "https://api.bilibili.com/x/web-interface/view?aid=" + urlpkg.QueryEscape(aid)
	req, err := http.NewRequest(http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Apifox/1.0.0 (https://www.apifox.cn)")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxAPIResponseBytes))
	if err != nil {
		return "", err
	}
	var view avViewResp
	if err := json.Unmarshal(body, &view); err != nil {
		return "", err
	}
	if view.Code != 0 || view.Data.BVID == "" {
		return "", fmt.Errorf("av%s 换 BV 失败: code=%d", aid, view.Code)
	}
	return view.Data.BVID, nil
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
