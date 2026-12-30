package routes

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestTheGitHubLinkRelayPageServesItsScriptToABrowserThatSendsNoCredential(t *testing.T) {
	t.Parallel()
	handler, cookies := linkRouter(t, linkSettings)
	for _, address := range []struct {
		host     string
		fallback bool
	}{
		{"dispatch.example", false},
		{"100.64.0.1:8766", true},
		{"dispatch_dev.example", true},
	} {
		t.Run(address.host, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, linkOrigin+"/auth/github/complete", nil)
			request.Host = address.host
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusOK {
				t.Fatalf("the relay page: %d %s, want 200", response.Code, response.Body.String())
			}
			for name, want := range map[string]string{
				"Content-Type":           "text/html; charset=utf-8",
				"Cache-Control":          "no-store",
				"Referrer-Policy":        "no-referrer",
				"X-Frame-Options":        "DENY",
				"X-Content-Type-Options": "nosniff",
			} {
				if got := response.Header().Get(name); got != want {
					t.Errorf("the relay page's %s is %q, want %q", name, got, want)
				}
			}
			if cookies := response.Result().Cookies(); len(cookies) != 0 {
				t.Errorf("the relay page set the cookies %v, want none", cookies)
			}

			_, rest, opened := strings.Cut(response.Body.String(), "<script>")
			script, _, closed := strings.Cut(rest, "</script>")
			if !opened || !closed {
				t.Fatalf("the relay page holds no inline script: %s", response.Body.String())
			}
			want := []string{policyAt(address.host, scriptSources(script)) + "; frame-ancestors 'none'"}
			if address.fallback {
				want = fallbackPolicies(scriptSources(script))
			}
			if got := response.Header().Values("Content-Security-Policy"); !slices.Equal(got, want) {
				t.Errorf("the relay page's Content-Security-Policy is %q, want separate header values %q, which admit its own script", got, want)
			}

			start := httptest.NewRequest(http.MethodPost, linkOrigin+"/auth/github/start", nil)
			start.Host = address.host
			start.Header.Set("Origin", linkOrigin)
			for _, cookie := range cookies {
				start.AddCookie(cookie)
			}
			onward := httptest.NewRecorder()
			handler.ServeHTTP(onward, start)
			if onward.Code != http.StatusOK || !strings.Contains(onward.Body.String(), `<meta http-equiv="refresh"`) {
				t.Fatalf("the link start's onward page: %d %s, want 200 and a page that continues to GitHub", onward.Code, onward.Body.String())
			}
			want = []string{policyAt(address.host, "") + "; frame-ancestors 'none'"}
			if address.fallback {
				want = fallbackPolicies("")
			}
			if got := onward.Header().Values("Content-Security-Policy"); !slices.Equal(got, want) {
				t.Errorf("the link start's onward page's Content-Security-Policy is %q, want separate header values %q with no script hash", got, want)
			}
		})
	}
}
