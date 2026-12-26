package legiontest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
)

const ControllerBrokerToken = "broker-access-token-9f3a"

type StubBroker struct {
	URL    string
	Trades atomic.Int64
	mu     sync.Mutex
	forms  []url.Values
}

func NewStubBroker(t *testing.T, refusal string) *StubBroker {
	return NewStubBrokerFixingASession(t, refusal, "")
}

func NewStubBrokerFixingASession(t *testing.T, refusal, fixed string) *StubBroker {
	t.Helper()
	broker := &StubBroker{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		broker.Trades.Add(1)
		form := url.Values{}
		if err := r.ParseForm(); err == nil {
			form = r.PostForm
		}
		session := form.Get("session")
		broker.mu.Lock()
		broker.forms = append(broker.forms, form)
		broker.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		said, code := refusal, "invalid_grant"
		if said == "" && fixed != "" && session != fixed {
			said, code = "this machine's tokens name the session "+fixed, "invalid_request"
		}
		if said != "" {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": code, "error_description": said})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": ControllerBrokerToken, "token_type": "DPoP", "expires_in": 3600,
			"issued_token_type": "urn:ietf:params:oauth:token-type:access_token",
		})
	}))
	t.Cleanup(server.Close)
	broker.URL = server.URL
	return broker
}

func (b *StubBroker) TradedSessions() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	asked := make([]string, 0, len(b.forms))
	for _, form := range b.forms {
		asked = append(asked, form.Get("session"))
	}
	return asked
}

func (b *StubBroker) TradedLauncherCredential() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	asked := make([]string, 0, len(b.forms))
	for _, form := range b.forms {
		asked = append(asked, form.Get("launcher_credential"))
	}
	return asked
}
