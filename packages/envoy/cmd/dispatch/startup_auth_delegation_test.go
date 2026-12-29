package main

import (
	"errors"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func TestDispatchStartupVerifierServesDelegation(t *testing.T) {
	t.Parallel()
	fixture := ciphertest.NewDelegationRig(t)
	if fixture.Response.Status != http.StatusOK || fixture.Response.AccessToken == "" {
		t.Fatalf("real broker delegation issuance = %d %s; want 200 and an access token", fixture.Response.Status, fixture.Response.Body)
	}
	const origin = "https://dispatch.example"
	boot := bootConfig{
		AgentSecretsURL:       fixture.Broker.URL,
		AgentSecretsTokenFile: writeFile(t, "dispatch-account-token", fixture.Broker.UIToken),
	}
	verifier, err := brokerTokenVerifier(boot, storetest.Open(t), origin)
	if err != nil {
		t.Fatalf("build the shipped broker token verifier: %v", err)
	}
	caller := ciphertokentest.NewCallerWith(t, fixture.Daemon.Key)
	request := caller.Signed(t, http.MethodGet, origin+"/api/v2/me", fixture.Response.AccessToken)
	verified, err := verifier.Verify(t.Context(), request)
	if err != nil {
		t.Fatalf("the shipped verifier refused a broker-issued delegated token: %v", err)
	}
	if !verified.Delegated || verified.Session != fixture.Subject.Session || verified.ActingSession != "legion-daemon:ACME" {
		t.Fatalf("verified caller = %+v; want delegated subject %q and acting session legion-daemon:ACME", verified, fixture.Subject.Session)
	}
	wrongKey := ciphertokentest.NewCaller(t)
	if _, err := verifier.Verify(t.Context(), wrongKey.Signed(t, http.MethodGet, origin+"/api/v2/me", fixture.Response.AccessToken)); !errors.Is(err, ciphertoken.ErrKeyMismatch) {
		t.Fatalf("a delegated token presented with another key = %v; want ErrKeyMismatch", err)
	}
}
