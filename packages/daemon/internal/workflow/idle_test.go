package workflow

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/pods"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

var (
	idleNow      = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	idleContract = 47
)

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
				State:      supervise.StateIdle,
				LastTurnAt: idleNow.Add(-20 * time.Minute),
				ActivityAt: idleNow.Add(-15 * time.Minute),
			},
			{
				Token: "legion-legion-legion-209-tester", Role: claim.RoleTester, State: supervise.StateQueued,
			},
		},
	}
}

func TestEveryIdleHoldHasANameOfItsOwn(t *testing.T) {
	t.Parallel()
	seen := map[string]IdleHold{}
	for hold := IdleHoldNone; hold <= IdleHoldPaused; hold++ {
		name := hold.String()
		if name == "unknown" {
			t.Fatalf("hold %d has no name", int(hold))
		}
		if other, taken := seen[name]; taken {
			t.Fatalf("holds %d and %d are both %q", int(other), int(hold), name)
		}
		seen[name] = hold
	}
	if got := (IdleHoldPaused + 1).String(); got != "unknown" {
		t.Fatalf("an unmapped hold prints %q, want unknown", got)
	}
}
