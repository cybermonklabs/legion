package cipherappops_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/cipherappops"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api/unreadablekeysettest"
)

type bearer string

func (b bearer) Read() (string, error) { return string(b), nil }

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
