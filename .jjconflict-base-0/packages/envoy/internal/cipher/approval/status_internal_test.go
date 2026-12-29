package approval

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"golang.org/x/oauth2"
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
