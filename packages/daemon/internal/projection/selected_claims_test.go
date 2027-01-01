package projection

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestTheStateLaneHoldsAnExhaustedClaimAsTheFailedClaimItIsStoredAs(t *testing.T) {
	t.Parallel()
	token, err := claim.NewToken("legion", "LEGION-1", claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	rows := []record.PhaseRow{{Role: claim.RoleArchitect, Claim: token}}
	c := &supervise.Claim{Token: token, Project: "legion", Issue: "LEGION-1", Tree: "LEGION-1", Role: claim.RoleArchitect, State: supervise.StateExhausted}
	states := SelectedClaimStates("LEGION-1", rows, nil, []*supervise.Claim{c}, "legion")
	if got := states[claim.RoleArchitect]; got != supervise.StateFailed {
		t.Fatalf("the lane holds the exhausted claim as %q, want %q: a daemon of the previous release reads the lane's baselines and queued changes after a rollback",
			got, supervise.StateFailed)
	}
}
