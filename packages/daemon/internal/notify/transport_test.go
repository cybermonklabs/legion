package notify

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// presentingTransport stands in for the daemon's broker credential (cipherclient.NewTokenTransport):
// it sets the one Authorization the publisher's every request must carry, and sends the request on.
type presentingTransport struct{ authorization string }

func (p presentingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	presented := r.Clone(r.Context())
	presented.Header.Set("Authorization", p.authorization)
	return http.DefaultTransport.RoundTrip(presented)
}

// TestNewWithTransportPresentsWhatItsTransportSets: a publisher made with a transport sends every
// call the daemon makes of the listener — the publish, the role lookup, the registration read and
// the clean stop — through that transport, so each carries the Authorization the transport sets and
// no bearer of the publisher's own. It follows no redirect: a 3xx is the listener's answer, never a
// request to another URL with the daemon's token and a proof of it. The control is New with a
// bearer: the same four calls carry `Bearer <token>`.
func TestNewWithTransportPresentsWhatItsTransportSets(t *testing.T) {
	const presented = "DPoP daemon-broker-token"
	var mu sync.Mutex
	seen := map[string]string{}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen[r.Method+" "+r.URL.Path] = r.Header.Get("Authorization")
		mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			if r.URL.Path == "/v1/roles/legion-example-controller" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"holder":"ses-controller"}`))
				return
			}
			http.NotFound(w, r)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	t.Cleanup(listener.Close)

	calls := func(t *testing.T, publisher *HTTPPublisher) map[string]string {
		t.Helper()
		mu.Lock()
		clear(seen)
		mu.Unlock()
		ctx := context.Background()
		if _, err := publisher.Publish(ctx, RoleTopicPrefix+"legion-example-architect", "a notice", map[string]any{}, "dedupe-1"); err != nil {
			t.Fatalf("Publish: %v", err)
		}
		if holder, _, err := publisher.RoleHolder(ctx, "legion-example-controller"); err != nil || holder != "ses-controller" {
			t.Fatalf("RoleHolder = %q, %v", holder, err)
		}
		if _, err := publisher.ReadSessionRegistration(ctx, "ses-role"); err != nil {
			t.Fatalf("ReadSessionRegistration: %v", err)
		}
		if _, err := publisher.DeleteSession(ctx, "ses-role", DeleteConditions{NotRegisteredAfter: time.Now()}); err != nil {
			t.Fatalf("DeleteSession: %v", err)
		}
		mu.Lock()
		defer mu.Unlock()
		return maps.Clone(seen)
	}
	want := func(authorization string) map[string]string {
		return map[string]string{
			"POST /v1/messages/publish":               authorization,
			"GET /v1/roles/legion-example-controller": authorization,
			"GET /v1/registry/ses-role":               authorization,
			"DELETE /v1/sessions/ses-role":            authorization,
		}
	}

	t.Run("through the transport", func(t *testing.T) {
		got := calls(t, NewWithTransport(listener.URL, presentingTransport{authorization: presented}))
		if !maps.Equal(got, want(presented)) {
			t.Fatalf("the listener saw %v, want every call carrying %q and nothing else", got, presented)
		}
	})
	t.Run("control: the bearer", func(t *testing.T) {
		got := calls(t, New(listener.URL, "envoy-token"))
		if !maps.Equal(got, want("Bearer envoy-token")) {
			t.Fatalf("the listener saw %v, want every call carrying the bearer", got)
		}
	})

	t.Run("a redirect is not followed", func(t *testing.T) {
		elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			t.Errorf("the publisher followed a redirect to %s %s carrying %q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}))
		t.Cleanup(elsewhere.Close)
		redirecting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, elsewhere.URL+r.URL.Path, http.StatusTemporaryRedirect)
		}))
		t.Cleanup(redirecting.Close)
		if _, err := NewWithTransport(redirecting.URL, presentingTransport{authorization: presented}).Publish(context.Background(),
			RoleTopicPrefix+"legion-example-architect", "a notice", map[string]any{}, "dedupe-2"); err == nil {
			t.Fatal("a publish the listener answered 307 succeeded, want the 307 read as the listener's refusal")
		}
	})
}

func TestWithdrawPostsOriginalKeysThroughBrokerTransport(t *testing.T) {
	const role = "legion-example-controller"
	keys := []string{"legion-outbox:41:1796011200000000", "legion-outbox:42:1796011200000000"}
	for _, tc := range []struct {
		name   string
		status int
	}{
		{"200 OK", http.StatusOK},
		{"204 No Content", http.StatusNoContent},
		{"404 Not Found on an older listener", http.StatusNotFound},
		{"307 Temporary Redirect is not followed", http.StatusTemporaryRedirect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/withdraw" {
					t.Errorf("withdrawal request = %s %s, want POST /v1/messages/withdraw", r.Method, r.URL.Path)
					http.NotFound(w, r)
					return
				}
				if got := r.Header.Get("Content-Type"); got != "application/json" {
					t.Errorf("Content-Type = %q, want application/json", got)
				}
				if got := r.Header.Get("Authorization"); got != "DPoP daemon-broker-token" {
					t.Errorf("Authorization = %q, want the transport's authorization", got)
				}
				var req struct {
					Role string   `json:"role"`
					Keys []string `json:"keys"`
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Role != role || !slices.Equal(req.Keys, keys) {
					t.Errorf("withdrawal body = %+v (%v), want %s and %q", req, err, role, keys)
				}
				if tc.status == http.StatusTemporaryRedirect {
					w.Header().Set("Location", "/redirected")
				}
				w.WriteHeader(tc.status)
			}))
			t.Cleanup(listener.Close)
			publisher := NewWithBrokerTransport(listener.URL, presentingTransport{"DPoP daemon-broker-token"})
			if !publisher.CanWithdraw() {
				t.Fatal("CanWithdraw() = false for an explicitly configured broker transport")
			}
			err := publisher.Withdraw(t.Context(), role, keys)
			if got := requests.Load(); got != 1 {
				t.Fatalf("listener got %d requests, want one", got)
			}
			if tc.status < 300 {
				if err != nil {
					t.Fatalf("Withdraw with HTTP %d: %v", tc.status, err)
				}
				return
			}
			var refusal *WithdrawalRefused
			if !errors.As(err, &refusal) || refusal.Status != tc.status {
				t.Fatalf("Withdraw = %v, want HTTP %d", err, tc.status)
			}
		})
	}
}

func TestWithdrawDistinguishesMissingBrokerTransportFromHTTPForbidden(t *testing.T) {
	var requests atomic.Int32
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if got := r.Header.Get("Authorization"); got != "" {
			t.Errorf("Authorization = %q, want none from the provided transport", got)
		}
		http.Error(w, "forbidden by https://listener-user:listener-secret@example.com", http.StatusForbidden)
	}))
	t.Cleanup(listener.Close)
	const role = "legion-example-controller"
	keys := []string{"legion-outbox:41:1796011200000000"}
	for _, publisher := range []*HTTPPublisher{
		New(listener.URL, "shared-bearer"),
		NewWithTransport(listener.URL, http.DefaultTransport),
		NewWithBrokerTransport(listener.URL, nil),
	} {
		if publisher.CanWithdraw() {
			t.Fatal("CanWithdraw() = true without a configured broker transport")
		}
		if err := publisher.Withdraw(t.Context(), role, keys); !errors.Is(err, ErrWithdrawalRequiresBroker) {
			t.Fatalf("Withdraw = %v, want ErrWithdrawalRequiresBroker", err)
		}
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("unsupported publishers made %d requests, want none", got)
	}

	// Explicit configuration is not proof that the transport actually authenticates.
	publisher := NewWithBrokerTransport(listener.URL, http.DefaultTransport)
	err := publisher.Withdraw(t.Context(), role, keys)
	var refusal *WithdrawalRefused
	if !errors.As(err, &refusal) || refusal.Status != http.StatusForbidden || errors.Is(err, ErrWithdrawalRequiresBroker) {
		t.Fatalf("Withdraw = %v, want the listener's HTTP 403, not the local transport sentinel", err)
	}
	if got := err.Error(); strings.Contains(got, "listener-secret") || strings.Contains(got, "listener-user") ||
		!strings.Contains(got, "403") || !strings.Contains(got, "[a URL with credentials]") {
		t.Errorf("Withdraw error = %q, want the status and redacted refusal", got)
	}
	if got := requests.Load(); got != 1 {
		t.Errorf("explicitly configured publisher made %d requests, want one", got)
	}
}

func TestWithdrawRedactsRequestError(t *testing.T) {
	publisher := NewWithBrokerTransport("http://listener-user:listener-secret@localhost:invalid", http.DefaultTransport)
	err := publisher.Withdraw(t.Context(), "legion-example-controller", []string{"legion-outbox:41:1796011200000000"})
	var refusal *WithdrawalRefused
	if err == nil || errors.Is(err, ErrWithdrawalRequiresBroker) || errors.As(err, &refusal) {
		t.Fatalf("Withdraw = %v, want a request error, not an HTTP refusal or the local transport sentinel", err)
	}
	if got := err.Error(); strings.Contains(got, "listener-secret") || !strings.Contains(got, "address does not parse") {
		t.Errorf("Withdraw error = %q, want the parse failure without the URL credential", got)
	}
}
