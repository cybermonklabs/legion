//go:build testhooks

package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
)

func TestBrokerApprovalKeepsTheAdmittedKey(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		changeKey  bool
		wantStatus int
		wantRelays int
	}{
		{name: "same key", wantStatus: http.StatusOK, wantRelays: 1},
		{name: "changed key", changeKey: true, wantStatus: http.StatusUnauthorized},
	} {
		t.Run(row.name, func(t *testing.T) {
			hold := newGoogleHold(t)
			const person = "ada@" + holdDomainOfTheseTests
			hold.signIn(person, "g-ada")
			broker := newFakeBrokerRig(t)
			stub := ciphertokentest.NewStubBroker(t)
			handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
				store: hold.database, standing: hold.membership, agentSecretsURL: broker.server.URL,
				brokerTokens: stubBrokerTokens(t, stub),
			})
			caller := newBrokerCaller(t)
			const token = "the-broker-token-for-the-decision"
			answer := approveOnlyAnswer(caller.jkt)
			answer.Person = person
			stub.Says(token, answer)
			if row.changeKey {
				fresh := answer
				fresh.Thumbprint = newBrokerCaller(t).jkt
				served.Deps.TestHooks.BrokerTokenAdmitted = func(context.Context) { stub.Says(token, fresh) }
			}
			const decision = "/v1/credential-requests/rec1/approve"
			got := httpServe(handler, caller.presenting(t, http.MethodPost, "/api"+decision, token, map[string]string{"code": "ABCD-1234"}))
			if got.Code != row.wantStatus {
				t.Fatalf("broker approval = HTTP %d %s, want %d", got.Code, got.Body, row.wantStatus)
			}
			if row.changeKey && gateRefusalOf(got).Code != "BROKER_TOKEN_KEY_MISMATCH" {
				t.Fatalf("broker approval = HTTP %d %s, want BROKER_TOKEN_KEY_MISMATCH", got.Code, got.Body)
			}
			if asked := stub.Count(); asked != 2 {
				t.Fatalf("broker answered %d introspections, want admission and credential-write checks", asked)
			}
			relays := 0
			for _, call := range broker.relaysSince(0) {
				if call.route == "POST "+decision {
					relays++
				}
			}
			if relays != row.wantRelays {
				t.Fatalf("broker received %d approvals, want %d", relays, row.wantRelays)
			}
		})
	}
}
