package approval

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"golang.org/x/oauth2"

	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

func TestSignInFailureCodeReadsATokenEndpointCodeOnlyFromARefusal(t *testing.T) {
	answered := func(status int, code string) error {
		return &oauth2.RetrieveError{Response: &http.Response{StatusCode: status}, ErrorCode: code}
	}
	for _, c := range []struct {
		name string
		err  error
		want string
	}{
		{"a 503 naming invalid_grant", answered(http.StatusServiceUnavailable, codeInvalidGrant), ""},
		{"a 500 naming invalid_client", answered(http.StatusInternalServerError, codeInvalidClient), ""},
		{"a 429 naming redirect_uri_mismatch", answered(http.StatusTooManyRequests, codeRedirectURIMismatch), ""},
		{"a 408 naming unauthorized_client", answered(http.StatusRequestTimeout, codeUnauthorizedClient), ""},
		{"a 200 naming invalid_grant", answered(http.StatusOK, codeInvalidGrant), ""},
		{"a 400 naming access_denied", answered(http.StatusBadRequest, "access_denied"), ""},
		{"a 400 naming no code", answered(http.StatusBadRequest, ""), ""},
		{"a 400 naming invalid_grant", answered(http.StatusBadRequest, codeInvalidGrant), codeInvalidGrant},
		{"a 403 naming unauthorized_client", answered(http.StatusForbidden, codeUnauthorizedClient), codeUnauthorizedClient},
		{"a wrapped 401 naming invalid_client", fmt.Errorf("oidc: exchange code: %w", answered(http.StatusUnauthorized, codeInvalidClient)), codeInvalidClient},
		{"an exchange whose caller left mid-answer", fmt.Errorf("oidc: exchange code: %w: %w", context.DeadlineExceeded, errors.New("oauth2: cannot fetch token: context deadline exceeded")), ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := signInFailureCode(c.err); got != c.want {
				t.Fatalf("signInFailureCode(%v) = %q, want %q", c.err, got, c.want)
			}
		})
	}
}

//nolint:paralleltest // it replaces the process's default logger (logtest.SetDefault).
func TestAProvidersRefusalLogsNoCredentialInItsCode(t *testing.T) {
	pending, err := json.Marshal(pendingSignIn{State: "a-state", Next: approvePrefix + strings.Repeat("a", 64)})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, code, want string }{
		{"a code", "access_denied", "error=access_denied"},
		{"a URL in its place", "https://demouser7q:demopass9z-not-a-secret@id.example.test", `error="(not printed)"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			var logged logtest.Buffer
			logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))
			request := httptest.NewRequest(http.MethodGet, "/signin/callback?"+url.Values{"state": {"a-state"}, "error": {c.code}}.Encode(), nil)
			request.AddCookie(&http.Cookie{Name: signInCookie, Value: base64.RawURLEncoding.EncodeToString(pending)})
			response := httptest.NewRecorder()
			(&Page{}).ServeCallback(response, request, Session{})
			if response.Code != http.StatusForbidden || !strings.Contains(logged.String(), c.want) || strings.Contains(logged.String(), "demopass9z") {
				t.Errorf("the callback answered %d and logged:\n%s\nwant 403 and %s", response.Code, logged.String(), c.want)
			}
		})
	}
}
