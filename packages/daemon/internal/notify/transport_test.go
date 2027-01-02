package notify

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func newTestPublisher(server *httptest.Server, token string) *HTTPPublisher {
	publisher := New(server.URL, token)
	publisher.client.Transport = server.Client().Transport
	return publisher
}

type presentingTransport struct {
	next          http.RoundTripper
	authorization string
}

func (p presentingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	presented := r.Clone(r.Context())
	presented.Header.Set("Authorization", p.authorization)
	return p.next.RoundTrip(presented)
}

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
		if holder, err := publisher.RoleHolder(ctx, "legion-example-controller"); err != nil || holder.Session != "ses-controller" {
			t.Fatalf("RoleHolder = %q, %v", holder.Session, err)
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
		transport := presentingTransport{next: listener.Client().Transport, authorization: presented}
		got := calls(t, NewWithTransport(listener.URL, transport, ""))
		if !maps.Equal(got, want(presented)) {
			t.Fatalf("the listener saw %v, want every call carrying %q and nothing else", got, presented)
		}
	})
	t.Run("control: the bearer", func(t *testing.T) {
		got := calls(t, newTestPublisher(listener, "envoy-token"))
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
		transport := presentingTransport{next: redirecting.Client().Transport, authorization: presented}
		if _, err := NewWithTransport(redirecting.URL, transport, "").Publish(context.Background(),
			RoleTopicPrefix+"legion-example-architect", "a notice", map[string]any{}, "dedupe-2"); err == nil {
			t.Fatal("a publish the listener answered 307 succeeded, want the 307 read as the listener's refusal")
		}
	})
}

func TestSendPreservesAnExplicitSourceSession(t *testing.T) {
	t.Parallel()
	const daemon, explicit = "legion-daemon:EXAMPLE", "ses_existing_sender"
	requests := make(chan string, 3)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request listenerwire.SendRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("read direct send: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		requests <- request.SourceSession
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(listener.Close)
	transport := presentingTransport{next: listener.Client().Transport, authorization: "DPoP fixture-token"}
	proved := NewWithTransport(listener.URL, transport, daemon)
	for _, tt := range []struct {
		publisher    *HTTPPublisher
		given, wants string
	}{
		{proved, "", daemon},
		{proved, explicit, explicit},
		{newTestPublisher(listener, "fixture-bearer"), "", ""},
	} {
		if err := tt.publisher.Send(t.Context(), Message{Target: "ses_recipient", SourceSession: tt.given, Text: "Review is ready."}); err != nil {
			t.Fatal(err)
		}
		select {
		case got := <-requests:
			if got != tt.wants {
				t.Fatalf("direct send with source %q named %q, want %q", tt.given, got, tt.wants)
			}
		default:
			t.Fatal("the listener did not read the direct send")
		}
	}
}
