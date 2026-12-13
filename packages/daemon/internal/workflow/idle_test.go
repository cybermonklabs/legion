package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

var (
	idleNow    = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	idlePeriod = 10 * time.Minute
)

func idleChild() pods.IdleView {
	return pods.IdleView{
		Issue: "LEGION-209", Project: "legion", Tree: "LEGION-208", Found: true,
		StepStanding: pods.StepStanding{Phase: phase.Implementing}, Status: "in_progress", Generation: 3,
		Root: pods.IdleRoot{Phase: phase.Admitted, Status: "in_progress", Generation: 2},
		Claims: []pods.IdleClaim{
			{Token: "legion-legion-legion-209-implementer", Role: claim.RoleImplementer,
				State: supervise.StateIdle, PluginContract: 47, ServingGeneration: 3,
				ServingEntry: 3, RowEntry: 3, LastTurnAt: idleNow.Add(-20 * time.Minute),
				ActivityAt: idleNow.Add(-15 * time.Minute), UpdatedAt: idleNow.Add(-15 * time.Minute)},
			{Token: "legion-legion-legion-209-tester", Role: claim.RoleTester, State: supervise.StateSuspended,
				PluginContract: 11, UpdatedAt: idleNow.Add(-40 * time.Minute)},
		},
	}
}

func TestEveryIdleHoldHasANameOfItsOwn(t *testing.T) {
	t.Parallel()
	seen := map[string]IdleHold{}
	for hold := IdleHoldNone; hold <= IdleHoldUnownedWorkspaceNoReader; hold++ {
		name := hold.String()
		if name == "unknown" {
			t.Fatalf("hold %d has no name", int(hold))
		}
		if other, taken := seen[name]; taken {
			t.Fatalf("holds %d and %d are both %q", int(other), int(hold), name)
		}
		seen[name] = hold
	}
	if got := IdleHold(int(IdleHoldUnownedWorkspaceNoReader) + 1).String(); got != "unknown" {
		t.Fatalf("an unmapped hold prints %q, want unknown", got)
	}
	if IdleHoldWorkspaceNoReader.String() != "workspace_no_reader" || IdleHoldUnownedWorkspaceNoReader.String() != "unowned_workspace_no_reader" {
		t.Fatalf("the holds of a pod no path can read are named %q and %q, want workspace_no_reader and unowned_workspace_no_reader",
			IdleHoldWorkspaceNoReader, IdleHoldUnownedWorkspaceNoReader)
	}
}
