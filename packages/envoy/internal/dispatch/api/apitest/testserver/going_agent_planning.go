//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
)

func (w CommandWitness) PlannerLease(t *testing.T, as http.Handler, words string) (*core.AgentListener, agentwire.ClaimedRun) {
	t.Helper()
	StartBarRun(t, as, apiMoveGoing.GoingRunInputForTest{Words: words, Line: "ask"})
	_, listener := AgentOf(w.Server, t.Context())
	t.Cleanup(func() { stopInTest(listener) })
	if _, refusal := core.AgentListenerHelloForTest(listener, t.Context(), agentwire.HelloRequest{Instance: "lease-witness"}); refusal != nil {
		t.Fatalf("say hello: %v", refusal)
	}
	claim, refusal := core.AgentListenerClaimForTest(listener, t.Context(), agentwire.ClaimRequest{Instance: "lease-witness"})
	if refusal != nil || claim.Run == nil {
		t.Fatalf("claim the run: %+v, %v", claim, refusal)
	}
	return listener, *claim.Run
}
