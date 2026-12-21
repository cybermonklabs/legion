package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/routes"
)

// requireMachineRefused fails t unless both versions' GitHub account status and a same-origin link
// start refuse a request headers and b describe with 403 BROWSER_SIGN_IN_REQUIRED, and the start
// sends it nowhere and sets no flow cookie: the request names no browser principal.
func requireMachineRefused(t *testing.T, what string, handler http.Handler, b browser, headers map[string]string) {
	t.Helper()
	send := func(method, path string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, principalOrigin+path, nil)
		request.Header.Set("Origin", principalOrigin)
		for name, value := range headers {
			request.Header.Set(name, value)
		}
		for _, cookie := range b {
			request.AddCookie(cookie)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	for _, path := range []string{"/api/v1/me/github-account", "/api/v2/me/github-account"} {
		if response := send(http.MethodGet, path); response.Code != http.StatusForbidden || errorCode(response) != "BROWSER_SIGN_IN_REQUIRED" {
			t.Errorf("%s: GET %s: %d %s, want 403 BROWSER_SIGN_IN_REQUIRED", what, path, response.Code, response.Body.String())
		}
	}
	start := send(http.MethodPost, "/auth/github/start")
	if start.Code != http.StatusForbidden || errorCode(start) != "BROWSER_SIGN_IN_REQUIRED" || start.Header().Get("Location") != "" {
		t.Errorf("%s: POST /auth/github/start: %d %s (Location %q), want 403 BROWSER_SIGN_IN_REQUIRED and no link", what, start.Code, start.Body.String(), start.Header().Get("Location"))
	}
	for _, cookie := range start.Result().Cookies() {
		if strings.Contains(cookie.Name, "github") {
			t.Errorf("%s: POST /auth/github/start set %s", what, cookie.Name)
		}
	}
}

// A machine credential beside a verified browser's own cookies names no principal, whoever owns
// it: the API reads a request carrying a bearer as the bearer's, and the deployment's shared token
// is no verified browser sign-in, so the account status refuses it, and the link start refuses
// every request that carries an Authorization header. The same browser without the bearer stays a
// principal.
func TestBrowserPrincipalABearerBesideAVerifiedBrowsersCookiesNamesNoPrincipal(t *testing.T) {
	t.Parallel()
	d := newPrincipalDatabase(t)
	pool := signInPool(t, "dispatch-client", "client-secret")
	handler := d.process(t, pool, testSigningKey)
	verified := verifiedSignIn(t, handler, pool, poolPerson(principalEmail, "subject-a"))
	requireMachineRefused(t, "the shared agent token beside the verified browser's cookies", handler, verified,
		map[string]string{"Authorization": "Bearer agent-token"})
	requirePrincipal(t, "the verified browser without the bearer", handler, verified)
}

// A header identity names a person and no principal: the header is no verified sign-in, so the
// account status refuses its person and the link start, on a server that runs no sign-in to send
// them to, refuses them too.
func TestBrowserPrincipalAHeaderIdentityNamesNoPrincipal(t *testing.T) {
	t.Parallel()
	boot, err := resolveBootConfig(envGetter(headerIdentityEnvironment(githubLinkSettings(nil))))
	if err != nil {
		t.Fatalf("resolve a header-identity boot: %v", err)
	}
	handler := routerFor(t, boot, routes.AppContextOptions{People: peopleStore(t), ServerURL: principalOrigin})
	requireMachineRefused(t, "a header identity", handler, nil, map[string]string{"X-Dispatch-User": principalEmail})
}
