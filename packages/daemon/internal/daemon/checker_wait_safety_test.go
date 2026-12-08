package daemon

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAWaitingCheckerKeepsUnpushedWorkAndAnotherActiveRolesPod(t *testing.T) {
	t.Parallel()
	plans := map[string]idleRigPlan{}
	for _, name := range []string{"verifying", "done", "lingering"} {
		plans[name] = idleRigPlan{TakeTurn: true, ExitsAsReleasedInProduction: true}
	}
	// Each case starts an independent architect beside the checker in the checker's live pod. The
	// pod's start gate holds that second start until the checker's session load settles, a timer
	// stillClock never fires, so the rig runs on the real clock, as the independent-hold proof does.
	rig := newIdleWakeRigWith(t, idleRigOptions{Clock: supervise.RealClock{}, BeforeBoot: func(r *idleWakeRig) {
		r.cfg.Projects[r.cfg.Project] = config.Project{ProductionCheck: claim.RoleImplementer}
	}}, plans, "verifying", "done", "lingering")
	for _, issue := range rig.issues {
		t.Run(issue.name, func(t *testing.T) {
			architect := rig.startArchitect(issue)
			rig.agents.setPlan(issue.key, string(claim.RoleArchitect), idleRigPlan{TakeTurn: true, HoldTurn: true})
			rig.deliver(architect, "Keep this independent role turn active until the proof releases it.")
			idleRigEventually(t, "the independent architect turn to start", func() bool {
				return rig.api.claim(rig.token(architect)).State == string(supervise.StateWorking)
			})
			checkerWaitStanding(t, rig, issue, issue.name)
			check := checkerWaitOpen(t, rig, issue, 1)
			wake := time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)
			checkerWaitReport(t, rig, issue, check, "pending", &wake)
			checkerWaitHeld(t, rig, issue, "in_turn")
			if !rig.kube.pod(issue.pod) || rig.kube.sandbox(issue.pod) == nil {
				t.Fatal("the checker's wait freed another active role's pod")
			}
			rig.agents.setPlan(issue.key, string(claim.RoleArchitect), idleRigPlan{TakeTurn: true})
			idleRigEventually(t, "the independent architect turn to finish", func() bool {
				return rig.api.claim(rig.token(architect)).State == string(supervise.StateIdle)
			})
			// Stop the independent role so the next protection must be the checker's disk, not
			// another role's workspace response.
			status, body := rig.api.request(http.MethodPost, "/legion/v1/operator/claims/"+string(rig.token(architect))+"/suspend", nil, true)
			if status != http.StatusOK && status != http.StatusAccepted {
				t.Fatalf("suspend independent architect = %d %s", status, body)
			}
			idleRigEventually(t, "the independent architect process to stop", func() bool {
				return rig.api.claim(rig.token(architect)).State == string(supervise.StateSuspended)
			})
			rig.agents.setPlan(issue.key, string(issue.role), idleRigPlan{TakeTurn: true, Unpushed: true, ExitsAsReleasedInProduction: true})
			checkerWaitHeld(t, rig, issue, "unpushed_work")
			if !rig.kube.pod(issue.pod) || rig.kube.sandbox(issue.pod) == nil {
				t.Fatal("an unpushed workspace lost its pod or Sandbox")
			}
			snapshot := readCheckOpenedAt(t, rig.pool, rig.records, check)
			rig.agents.setPlan(issue.key, string(issue.role), idleRigPlan{TakeTurn: true, ExitsAsReleasedInProduction: true})
			before := len(rig.agents.role(issue.key, string(issue.role)).Turns)
			rig.deliver(issue, "The workspace is pushed. Finish this turn so the workspace is checked again.")
			idleRigEventually(t, "the turn clearing the workspace decline", func() bool {
				return len(rig.agents.role(issue.key, string(issue.role)).Turns) >= before+2
			})
			rig.awaitReleased(issue)
			checkerWaitUnchanged(t, rig, snapshot)
			got := rig.api.claim(rig.token(architect))
			if got.State != string(supervise.StateSuspended) || got.SuspendedBy != string(supervise.SuspendedByOperator) {
				t.Fatalf("idle release changed an independent operator hold: %+v", got)
			}
		})
	}
	rig.kube.requireServed(t)
}
