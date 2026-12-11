package xiaohongshu

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Felix2yu/liuying-engine/site"
)

func TestIsInternationalHost(t *testing.T) {
	cases := map[string]bool{
		"rednote.com":       true,
		"www.rednote.com":   true,
		"WWW.REDNOTE.COM":   true,
		"xiaohongshu.com":   false,
		"www.xiaohongshu.com": false,
		"notrednote.com":    false,
	}
	for host, want := range cases {
		if got := isInternationalHost(host); got != want {
			t.Errorf("isInternationalHost(%q) = %v，想要 %v", host, got, want)
		}
	}
}

// TestFetchStateInternationalRedirect 模拟海外出口 IP 的典型路径：
// xiaohongshu.com 302 到 rednote.com。这里必须归类为 geo_blocked，
// 否则海外 runner 上每日探针会一直报「首屏结构已变」。
func TestFetchStateInternationalRedirect(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Host, "rednote.com") {
			_, _ = io.WriteString(w, stateHTML(videoState()))
			return
		}
		http.Redirect(w, r, "https://www.rednote.com/explore/"+noteID+"?xsec_token=x", http.StatusFound)
	}))
	defer srv.Close()

	// 把所有请求都导到本地 TLS 服务，但 URL 里的域名保持真实，
	// 这样 fetchState 看到的最终 URL 才是 rednote.com。
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
		},
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
	}}

	_, err := fetchState(context.Background(), client,
		"https://www.xiaohongshu.com/explore/"+noteID+"?xsec_token=x", nil)
	se, ok := site.AsResolveError(err)
	if !ok || se.Code != site.ErrGeoBlocked {
		t.Fatalf("分类 = %v（%v），想要 %s", se, err, site.ErrGeoBlocked)
	}
}
