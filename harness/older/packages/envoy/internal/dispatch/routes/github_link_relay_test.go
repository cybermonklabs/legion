package routes

import (
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTheGitHubLinkRelayPageServesItsScriptToABrowserThatSendsNoCredential(t *testing.T) {
	t.Parallel()
	handler, _ := linkRouter(t, linkSettings)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, linkOrigin+"/auth/github/complete", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("the relay page: %d %s, want 200", response.Code, response.Body.String())
	}
	for name, want := range map[string]string{
		"Content-Type":            "text/html; charset=utf-8",
		"Cache-Control":           "no-store",
		"Referrer-Policy":         "no-referrer",
		"Content-Security-Policy": "frame-ancestors 'none'",
		"X-Frame-Options":         "DENY",
		"X-Content-Type-Options":  "nosniff",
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
	sum := sha256.Sum256([]byte(script))
	source := "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
	if policy := response.Header().Get("Content-Security-Policy-Report-Only"); !strings.Contains(policy, "script-src 'self' "+source+";") {
		t.Errorf("the relay page's policy %q does not admit its own script, %s", policy, source)
	}
	for _, step := range []string{
		`new URLSearchParams(location.hash.slice(1))`,
		`history.replaceState(null, "", location.pathname)`,
		`fetch("/auth/github/complete", { method: "POST", body: body, credentials: "same-origin"`,
		`location.replace("/settings")`,
	} {
		if !strings.Contains(script, step) {
			t.Errorf("the relay page's script does not hold %s", step)
		}
	}
}
