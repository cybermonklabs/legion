package cipherappops_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/cipherappops"
	"github.com/sjawhar/envoy/internal/cipher/api/unreadablekeysettest"
)

// bearer is an Account that presents one token.
type bearer string

func (b bearer) Read() (string, error) { return string(b), nil }

// TestABrokerOutageKeepsItsRetryAfter: the broker answers 503 ISSUER_UNAVAILABLE, asking for a
// wait, when the key set of the issuer of the caller's own token could not be read. The client
// answers it as the broker's refusal, a *RefusedError with that status, code and Retry-After as the
// broker wrote it, a wait past a minute whole, and never as GitHub's answer, so its caller waits
// it out. The stand-in replays the broker's own answer, captured from its server
// (unreadablekeysettest). Named revert: drop the Retry-After from the refusal, and both rows fail.
func TestABrokerOutageKeepsItsRetryAfter(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, retryAfter string
	}{
		{"a 503 asking 5 s", "5"},
		{"a 503 asking 90 s", "90"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			outage := unreadablekeysettest.Read(t).JSONRoute.Asking(row.retryAfter)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { outage.Write(w) }))
			t.Cleanup(server.Close)

			answered, err := cipherappops.New(server.URL, bearer("account-token")).GetApp(t.Context())
			var refused *cipherappops.RefusedError
			if !errors.As(err, &refused) {
				t.Fatalf("GetApp = %+v, %v (%T); want *RefusedError", answered, err, err)
			}
			if refused.Status != http.StatusServiceUnavailable || refused.Code != "ISSUER_UNAVAILABLE" || refused.RetryAfter != row.retryAfter {
				t.Fatalf("RefusedError = %d %q Retry-After %q, want 503 ISSUER_UNAVAILABLE Retry-After %q", refused.Status, refused.Code, refused.RetryAfter, row.retryAfter)
			}
		})
	}
}
