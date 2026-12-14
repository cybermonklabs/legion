package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// idleNow is the moment the pod rules' tables decide at, and idlePeriod the quiet period they
// decide against. idleContract is the plugin contract a claim on the daemon's contract records;
// the rules read no contract.
var (
	idleNow      = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	idlePeriod   = 10 * time.Minute
	idleContract = 47
)

// idleChild is a child issue's pod in the workflow under a live root: one live implementer on the
// daemon's contract that finished its turn twenty minutes ago and reported five minutes later that
// it runs no background work with no reminder armed, and that owes its phase (record.PhaseOwed):
// it serves the issue's run and the entry its phases row stands on, which records no completion,
// and no merge forward holds it. Beside it is a tester the daemon suspended, and nothing is queued
// for either.
func idleChild() pods.IdleView {
	return pods.IdleView{
		Issue: "LEGION-209", Project: "legion", Tree: "LEGION-208", Found: true,
		StepStanding: pods.StepStanding{Phase: phase.Implementing, Planned: true,
			Running: []pods.RunningRow{{Task: "default", Kind: "step", Position: 2, Role: "implementer", Agent: "implementer"}}},
		Status: "in_progress", Generation: 3,
		Root: pods.IdleRoot{Phase: phase.Admitted, Status: "in_progress", Generation: 2},
		Claims: []pods.IdleClaim{
			{
				Token: "legion-legion-legion-209-implementer", Role: claim.RoleImplementer,
				State: supervise.StateIdle, PluginContract: idleContract, ServingGeneration: 3,
				ServingEntry: 3, RowEntry: 3,
				WorkTask: "default", WorkRole: claim.RoleImplementer, WorkPhase: phase.Implementing,
				LastTurnAt: idleNow.Add(-20 * time.Minute),
				ActivityAt: idleNow.Add(-15 * time.Minute), UpdatedAt: idleNow.Add(-15 * time.Minute),
			},
			{
				Token: "legion-legion-legion-209-tester", Role: claim.RoleTester, State: supervise.StateSuspended,
				PluginContract: 11, UpdatedAt: idleNow.Add(-40 * time.Minute),
			},
		},
	}
}

// Every hold the rule can report has a name of its own, which is what the daemon records of a pod
// it kept: two holds that printed the same would make the record unreadable.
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
