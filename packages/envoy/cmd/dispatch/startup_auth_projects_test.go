package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cipheroauth"
	"github.com/cybermonklabs/legion/packages/envoy/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestDispatchNeverAsksTheBrokerForTheEffectiveProjects(t *testing.T) {
	t.Parallel()
	const origin, token = "https://dispatch.example", "a-session-token-the-broker-issued"
	broker, caller := ciphertokentest.NewStubBroker(t), ciphertokentest.NewCaller(t)
	broker.Says(token, ciphertoken.Introspection{
		Active:       true,
		Session:      "ses_projects",
		Person:       "alice",
		ProjectScope: cipheroauth.ProjectScopeNamed,
		Projects:     []string{"INFRA"},
		ExpiresAt:    time.Now().Add(time.Hour).Unix(),
		ValidFor:     new(int64(8)),
		ClientID:     cipheroauth.ExchangeClientID,
		Thumbprint:   caller.JKT(),
	})
	var mu sync.Mutex
	var asked []url.Values
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "unreadable form", http.StatusBadRequest)
			return
		}
		mu.Lock()
		asked = append(asked, r.Form)
		mu.Unlock()
		broker.Server.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(front.Close)
	verifier, err := brokerTokenVerifier(bootConfig{
		AgentSecretsURL:       front.URL,
		AgentSecretsTokenFile: writeFile(t, "dispatch-account-token", "dispatchs-own-account-token"),
	}, storetest.Open(t), origin)
	if err != nil {
		t.Fatalf("build the shipped broker token verifier: %v", err)
	}
	if _, err := verifier.Verify(t.Context(), caller.Signed(t, http.MethodGet, origin+"/api/v2/me", token)); err != nil {
		t.Fatalf("the shipped verifier refused a session's token: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(asked) != 1 || asked[0].Get("token") != token {
		t.Fatalf("the broker was asked %d times, want once about the token", len(asked))
	}
	if asked[0].Has("envoy_projects") {
		t.Errorf("Dispatch asks the broker with envoy_projects=%q: the broker then asks Dispatch before it answers, so a token check in Dispatch waits for Dispatch",
			asked[0].Get("envoy_projects"))
	}
}
