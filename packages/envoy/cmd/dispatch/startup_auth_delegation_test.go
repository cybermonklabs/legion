package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/cipherfake"
	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestDispatchStartupVerifierServesDelegation(t *testing.T) {
	t.Parallel()
	broker := cipherfake.New()
	server := httptest.NewServer(broker)
	t.Cleanup(server.Close)
	caller := ciphertokentest.NewCaller(t)
	daemon := broker.MintToken(cipherfake.Token{
		Session: cipheroauth.LegionDaemonSessionPrefix + "ACME", Person: "daemon@example.com",
		ProjectScope: cipheroauth.ProjectScopeNamed, Projects: []string{"ACME"}, Scope: cipheroauth.ScopeLegionStatus,
		Thumbprint: caller.JKT(),
	})
	subject := cipherfake.Token{Session: "acme-agent", Person: "agent@example.com"}
	delegated := broker.MintDelegatedToken(daemon, subject)
	const origin = "https://dispatch.example"
	boot := bootConfig{
		AgentSecretsURL:       server.URL,
		AgentSecretsTokenFile: writeFile(t, "dispatch-account-token", "the-account-token-of-dispatch"),
	}
	giveUpBrokerTokenAt(&boot, clock.DeadlineAt(testwait.GiveUpAt(t)))
	verifier, err := brokerTokenVerifier(boot, storetest.Open(t), origin, nil)
	if err != nil {
		t.Fatalf("build the shipped broker token verifier: %v", err)
	}
	request := caller.Signed(t, http.MethodGet, origin+"/api/v2/me", delegated)
	verified, err := verifier.Verify(t.Context(), request)
	if err != nil {
		t.Fatalf("the shipped verifier refused a broker-issued delegated token: %v", err)
	}
	if !verified.Delegated || verified.Session != subject.Session || verified.ActingSession != "legion-daemon:ACME" {
		t.Fatalf("verified caller = %+v; want delegated subject %q and acting session legion-daemon:ACME", verified, subject.Session)
	}
	wrongKey := ciphertokentest.NewCaller(t)
	if _, err := verifier.Verify(t.Context(), wrongKey.Signed(t, http.MethodGet, origin+"/api/v2/me", delegated)); !errors.Is(err, ciphertoken.ErrKeyMismatch) {
		t.Fatalf("a delegated token presented with another key = %v; want ErrKeyMismatch", err)
	}
}
