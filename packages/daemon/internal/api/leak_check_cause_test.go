package api

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The state the fixture builds (populatedState) carries one leak-check cause: LEGION-210's
// failed implementer, whose launch tries the runtime refused because the shared public leak
// check could not be installed in its pod.

// The cause reaches both shapes a claim is served in. The controller's claim is on no claim view
// of the state — internal/projection puts it on no issue — so the operator routes, which
// `legion claims list` reads, are where its cause is read; every other claim carries it on its
// claim view as well.
func TestBothClaimShapesCarryTheLeakCheckCause(t *testing.T) {
	t.Parallel()
	const sentence = "the shared public leak check could not be installed: the pod's launcher could not unpack the check the daemon served: unexpected EOF"
	controller := supervise.Claim{
		Token: claim.ControllerToken("legion"), Role: claim.RoleController,
		State: supervise.StateLaunching, Budgets: supervise.Budgets{LaunchFailures: 1},
		LeakCheckCause: sentence,
	}

	encoded, err := json.Marshal(OperatorClaims{Claims: []OperatorClaim{operatorView(controller, supervise.StepRecord{})}})
	if err != nil {
		t.Fatalf("marshal the operator claim list: %v", err)
	}
	var list struct {
		Claims []map[string]any `json:"claims"`
	}
	if err := json.Unmarshal(encoded, &list); err != nil {
		t.Fatalf("read the operator claim list back: %v", err)
	}
	if len(list.Claims) != 1 || list.Claims[0]["leakCheckCause"] != sentence {
		t.Errorf("the operator claim list %s carries no leakCheckCause %q", encoded, sentence)
	}

	worker := controller
	worker.Token, worker.Role = "legion-legion-legion-209-implementer", claim.RoleImplementer
	if view := ClaimViewOf(worker); view.LeakCheckCause != sentence {
		t.Errorf("ClaimViewOf(the refused claim).LeakCheckCause = %q, want %q", view.LeakCheckCause, sentence)
	}
}
