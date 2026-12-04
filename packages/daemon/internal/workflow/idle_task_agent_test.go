package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// On a plan of two tasks whose implementer steps run under two agents that differ (impl-a and
// impl-b), while the implementer's phases row now names a's impl-a, idlePhaseOpen judges each
// live claim against the agent of its own open step (record.StepAgentClaim) and not against the
// role's phases row:
//   - when both tasks run and impl-b's phase reminder is due, the pod is held (IdleHoldReminder);
//   - when a is held so only b's step is open and impl-a's reminder is due, impl-a works no open
//     step and the pod is released.
//
// The fault it catches is idlePhaseOpen reading the role's phases row (its control: removing the
// StepAgentClaim branch in idlePhaseOpen so it always reads record.WorkerClaim over view.Phases,
// under which subtest 1 releases the pod and subtest 2 holds it).
func TestTheIdleReleaseReadsEachTasksStepsAgent(t *testing.T) {
	t.Parallel()
	const key = "LEGION-209"
	implA := agentClaim(t, key, "impl-a")
	implB := agentClaim(t, key, "impl-b")

	base := idleChild()
	base.Planned = true
	base.Phases = map[claim.Role]pods.IdlePhase{
		claim.RoleImplementer: {Claim: implA, StepTask: "a"},
	}
	template := base.Claims[0]
	liveOf := func(token claim.Token, due bool) pods.IdleClaim {
		c := template
		c.Role, c.Token = claim.RoleImplementer, token
		if due {
			c.ActivityNextReminderAt = idleNow.Add(-time.Minute)
		}
		return c
	}

	for _, tc := range []struct {
		name      string
		aHeld     bool
		aDue      bool
		bDue      bool
		wantHold  IdleHold
		wantRel   bool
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
				{Task: "a", Held: tc.aHeld, Kind: "step", Position: 1, Role: string(claim.RoleImplementer), Agent: "impl-a", At: 1, ByTask: true},
				{Task: "b", Kind: "step", Position: 1, Role: string(claim.RoleImplementer), Agent: "impl-b", At: 1, ByTask: true},
			}
			view.Claims = []pods.IdleClaim{
				liveOf(implA, tc.aDue),
				liveOf(implB, tc.bDue),
			}
			got := IdleRelease(view, idleNow, idlePeriod, runtime.PodImageConfigured, false)
			if got.Hold != tc.wantHold || got.Release != tc.wantRel {
				t.Fatalf("IdleRelease = %+v, want Hold=%s Release=%t", got, tc.wantHold, tc.wantRel)
			}
		})
	}
}
