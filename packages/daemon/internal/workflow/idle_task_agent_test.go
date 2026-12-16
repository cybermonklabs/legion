package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// On a plan of two tasks whose implementer steps run under different agents (impl-a and impl-b),
// idlePhaseOpen judges each live claim against its own stored open-run projection
// (IdleClaim.WorkTask, WorkRole and WorkPhase), never another task's worker:
//   - when both tasks run and impl-b's phase reminder is due, the pod is held (IdleHoldReminder);
//   - when a is held so only b's step is open and impl-a's reminder is due, impl-a works no open
//     step and the pod is released.
//
// Reading the role alone instead of each claim's task would hold the pod in the second case;
// recognizing only a's worker would release it in the first.
func TestTheIdleReleaseReadsEachTasksStepsAgent(t *testing.T) {
	t.Parallel()
	const key = "LEGION-209"
	implA := agentClaim(t, key, "impl-a")
	implB := agentClaim(t, key, "impl-b")

	base := idleChild()
	base.Planned = true
	template := base.Claims[0]
	liveOf := func(task string, token claim.Token, due bool) pods.IdleClaim {
		c := template
		c.Role, c.Token = claim.RoleImplementer, token
		c.WorkTask, c.WorkRole, c.WorkPhase = task, claim.RoleImplementer, phase.Implementing
		if due {
			c.ActivityNextReminderAt = idleNow.Add(-time.Minute)
		}
		return c
	}

	for _, tc := range []struct {
		name     string
		aHeld    bool
		aDue     bool
		bDue     bool
		wantHold IdleHold
		wantRel  bool
	}{
		{
			name:     "task b's agent has a due reminder",
			bDue:     true,
			wantHold: IdleHoldReminder,
			wantRel:  false,
		},
		{
			name:     "task a is held and only task b is open while task a's agent has a due reminder",
			aHeld:    true,
			aDue:     true,
			wantHold: IdleHoldNone,
			wantRel:  true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view := base
			view.Running = []pods.RunningRow{
				{Task: "a", Held: tc.aHeld, Kind: "step", Position: 1, Role: string(claim.RoleImplementer), Agent: "impl-a", At: 1},
				{Task: "b", Kind: "step", Position: 1, Role: string(claim.RoleImplementer), Agent: "impl-b", At: 1},
			}
			view.Claims = []pods.IdleClaim{
				liveOf("a", implA, tc.aDue),
				liveOf("b", implB, tc.bDue),
			}
			got := IdleRelease(view, idleNow, idlePeriod, runtime.PodImageConfigured, false)
			if got.Hold != tc.wantHold || got.Release != tc.wantRel {
				t.Fatalf("IdleRelease = %+v, want Hold=%s Release=%t", got, tc.wantHold, tc.wantRel)
			}
		})
	}
}
