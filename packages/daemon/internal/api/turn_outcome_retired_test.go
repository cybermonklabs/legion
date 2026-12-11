package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestTurnOutcomeAfterIssueCloseNamesTheRetiredClaim(t *testing.T) {
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	registered := h.registered(boot, "ses_implementer")
	request := claim.TurnOutcomeRequest{
		ClaimToken: token, SessionID: "ses_implementer", Secret: registered.Secret,
		Generation: registered.Generation, Sequence: 1, Outcome: claim.TurnClean,
	}
	wrong := request
	wrong.Secret = "wrong secret"
	recorder, _ := h.turnOutcome(wrong)
	wantRefusal(t, recorder, claim.InvalidSecret.Status, claim.InvalidSecret.Message)
	machine, ok := h.supervisor.Machine(token)
	if !ok {
		t.Fatal("claim has no machine")
	}
	if err := machine.Handle(h.ctx, supervise.RequestIssueClose{Claim: token}); err != nil {
		t.Fatalf("close claim: %v", err)
	}
	if got := h.stored(token); got.State != supervise.StateRetired || len(got.CapabilityHash) != 0 {
		t.Fatalf("claim after close = %+v, want retired without a capability", got)
	}
	for _, report := range []claim.TurnOutcomeRequest{request, wrong} {
		recorder, _ = h.turnOutcome(report)
		refused(t, recorder, http.StatusConflict, "CLAIM_RETIRED")
	}
	h.supervisor.mu.Lock()
	delete(h.supervisor.machines, token)
	h.supervisor.mu.Unlock()
	recorder, _ = h.turnOutcome(request)
	refused(t, recorder, http.StatusConflict, "CLAIM_RETIRED")
	unknown := request
	unknown.ClaimToken = "legion-legion-legion-999-implementer"
	recorder, _ = h.turnOutcome(unknown)
	wantRefusal(t, recorder, claim.InvalidSecret.Status, claim.InvalidSecret.Message)
	if got := h.stored(token).TurnOutcomes; len(got) != 0 {
		t.Fatalf("retired claim recorded outcomes: %+v", got)
	}
}
