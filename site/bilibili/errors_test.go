package bilibili

import (
	"net/http"
	"testing"

	"github.com/Felix2yu/liuying-engine/site"
)

// TestApplyVideoInfoErrorCodes 保证 view 接口的业务错误被正确分类，
// 免得风控（-412）或稿件删除（-404）都被报成「站点改版」。
func TestApplyVideoInfoErrorCodes(t *testing.T) {
	cases := []struct {
		code int
		want site.ErrorCode
	}{
		{code: -404, want: site.ErrNotFound},
		{code: -403, want: site.ErrGeoBlocked},
		{code: -412, want: site.ErrRateLimited},
		{code: -352, want: site.ErrRateLimited},
		{code: -799, want: site.ErrRateLimited},
	}
	for _, tc := range cases {
		resp := &biliVideoInfoResp{Code: tc.code}
		_, err := applyVideoInfo(&Video{BV: "BV1"}, resp)
		se, ok := site.AsResolveError(err)
		if !ok || se.Code != tc.want {
			t.Errorf("code=%d 的分类 = %v（%v），想要 %s", tc.code, se, err, tc.want)
		}
	}

	// 未知业务错误保持原样（由调用方按 upstream_changed 处理）。
	resp := &biliVideoInfoResp{Code: -999}
	if _, err := applyVideoInfo(&Video{}, resp); err == nil {
		t.Fatal("未知 code 应当返回错误")
	}
}

// TestAPIBodyError 覆盖 HTTP 层的风控页识别：B 站对海外/数据中心 IP
// 常返回 412 或 200 + HTML，这些都不是「结构改版」。
func TestAPIBodyError(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   site.ErrorCode // 空表示应当放行
	}{
		{name: "正常 JSON", status: http.StatusOK, body: `{"code":0}`},
		{name: "200 但 HTML 风控页", status: http.StatusOK, body: "\n<!DOCTYPE html><html>出错啦</html>", want: site.ErrRateLimited},
		{name: "412 风控", status: http.StatusPreconditionFailed, body: "blocked", want: site.ErrRateLimited},
		{name: "403 拒绝", status: http.StatusForbidden, body: "forbidden", want: site.ErrRateLimited},
		{name: "429 限流", status: http.StatusTooManyRequests, body: "too many", want: site.ErrRateLimited},
		{name: "5xx 上游故障", status: http.StatusBadGateway, body: "bad gateway", want: site.ErrNetwork},
		{name: "其他非 200", status: http.StatusNotFound, body: "not found", want: site.ErrUpstreamChanged},
	}
	for _, tc := range cases {
		err := apiBodyError(tc.status, []byte(tc.body))
		if tc.want == "" {
			if err != nil {
				t.Errorf("%s：不该报错，得到 %v", tc.name, err)
			}
			continue
		}
		se, ok := site.AsResolveError(err)
		if !ok || se.Code != tc.want {
			t.Errorf("%s：分类 = %v（%v），想要 %s", tc.name, se, err, tc.want)
			continue
		}
		// 错误信息要带上证据，否则 issue 里只剩一句「结构已变」。
		if se.Message == "" {
			t.Errorf("%s：错误信息为空", tc.name)
		}
	}
}
