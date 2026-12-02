package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestATurnOutcomeNamingAHeldTakeIsDecodedAndRecorded(t *testing.T) {
	h := newTakeHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleArchitect)
	reg := h.registered(boot, "ses_architect")
	rr, got := h.turnOutcome(claim.TurnOutcomeRequest{AgentCaller: claim.AgentCaller{ClaimToken: token, SessionID: "ses_architect", Secret: reg.Secret},
		Generation: 1, Sequence: 1, Outcome: claim.TurnClean, Held: 4})
	if rr.Code != http.StatusOK || got != (claim.TurnOutcomeResponse{}) {
		t.Fatalf("report = %d %+v: %s, want 200 with no run", rr.Code, got, rr.Body)
	}
	if outcomes := h.stored(token).TurnOutcomes; len(outcomes) != 1 || outcomes[0].Sequence != 1 {
		t.Fatalf("turn outcomes = %+v, want the report recorded", outcomes)
	}
}
