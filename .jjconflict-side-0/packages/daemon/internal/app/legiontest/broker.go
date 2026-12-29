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

// ControllerBrokerToken is the access token the stub broker mints: a value no file and no
// environment value of the controller's may hold, since the session trades for its own.
const ControllerBrokerToken = "broker-access-token-9f3a"

// StubBroker is the secrets broker's token endpoint and nothing else: it answers every trade
// with ControllerBrokerToken, or, when refusal is set, with that OAuth refusal and a 400. It
// keeps the form each trade posted, which is where the session name and the launcher-credential
// parameter are read from.
type StubBroker struct {
	URL    string
	Trades atomic.Int64
	mu     sync.Mutex
	forms  []url.Values
}

// NewStubBroker serves POST /v1/oauth/token, answering refusal's words when it is not empty.
func NewStubBroker(t *testing.T, refusal string) *StubBroker {
	return NewStubBrokerFixingASession(t, refusal, "")
}

// NewStubBrokerFixingASession is NewStubBroker for a broker whose entry for this machine fixes
// the session fixed: a trade naming any other name is refused exactly as the exchange's
// ResolveSession refuses it (ErrSessionMismatch, invalid_request, naming the session the entry's
// tokens carry), and a trade naming that one is taken.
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

// TradedSessions is the session name each trade asked under, in order.
func (b *StubBroker) TradedSessions() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	asked := make([]string, 0, len(b.forms))
	for _, form := range b.forms {
		asked = append(asked, form.Get("session"))
	}
	return asked
}

// TradedLauncherCredential is what each trade said about the launcher credential its identity
// holds, in order: "false" declines it, and "" is a trade that asked by sending nothing.
func (b *StubBroker) TradedLauncherCredential() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	asked := make([]string, 0, len(b.forms))
	for _, form := range b.forms {
		asked = append(asked, form.Get("launcher_credential"))
	}
	return asked
}
