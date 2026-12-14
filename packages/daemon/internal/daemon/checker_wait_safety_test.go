package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// TestAWaitingCheckerKeepsUnpushedWorkAndAnotherActiveRolesPod keeps a waiting checker's pod for
// another role's turn and for unpushed work, in each standing. In a done issue and a lingering
// tree only the open check makes the pod the release's.
func TestAWaitingCheckerKeepsUnpushedWorkAndAnotherActiveRolesPod(t *testing.T) {
	t.Parallel()
	names := []string{"verifying", "done", "lingering"}
	plans := map[string]idleRigPlan{}
	for _, name := range names {
		plans[name] = idleRigPlan{TakeTurn: true, ExitsAsReleasedInProduction: true}
	}
	// Each case starts an independent architect beside the checker in the checker's live pod. The
	// pod's start gate holds that second start until the checker's session load settles, a timer
	// stillClock never fires, so the rig runs on the real clock, as the independent-hold proof does.
	rig := newIdleWakeRigWith(t, idleRigOptions{Clock: supervise.RealClock{}, BeforeBoot: func(r *idleWakeRig) {
		r.cfg.Projects[r.cfg.Project] = config.Project{ProductionCheck: claim.RoleImplementer}
	}}, plans, names...)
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
			// The checker's disk holds unpushed work before the other role's turn ends, so no
			// release between that end and the role's stop finds the pod idle.
			rig.agents.setPlan(issue.key, string(issue.role), idleRigPlan{TakeTurn: true, Unpushed: true, ExitsAsReleasedInProduction: true})
			rig.agents.setPlan(issue.key, string(claim.RoleArchitect), idleRigPlan{TakeTurn: true})
			idleRigEventually(t, "the independent architect turn to finish", func() bool {
				return rig.api.claim(rig.token(architect)).State == string(supervise.StateIdle)
			})
			// Stop the independent role so the next protection must be the checker's disk, not
			// another role's workspace response. A tree's root claim refuses the operator's stop,
			// so the daemon's own suspend of it ends its process, as a linger's does.
			enqueueOutbox(t, rig.pool, rig.records, mustOutboxRow(t, issue.key,
				record.SuperviseRequest{Op: "suspend", Tree: issue.key, Role: claim.RoleArchitect, Generation: 1}, time.Now()))
			checkerWaitState(t, rig, architect, supervise.StateSuspended)
			checkerWaitHeld(t, rig, issue, "unpushed_work")
			if !rig.kube.pod(issue.pod) || rig.kube.sandbox(issue.pod) == nil {
				t.Fatal("an unpushed workspace lost its pod or Sandbox")
			}
			snapshot := readCheckOpenedAt(t, rig.pool, rig.records, check)
			stored := *readIssue(t, rig.pool, issue.key)
			rig.agents.setPlan(issue.key, string(issue.role), idleRigPlan{TakeTurn: true, ExitsAsReleasedInProduction: true})
			before := len(rig.agents.role(issue.key, string(issue.role)).Turns)
			rig.deliver(issue, "The workspace is pushed. Finish this turn so the workspace is checked again.")
			idleRigEventually(t, "the turn clearing the workspace decline", func() bool {
				return len(rig.agents.role(issue.key, string(issue.role)).Turns) >= before+2
			})
			rig.awaitReleased(issue)
			checkerWaitUnchanged(t, rig, snapshot, stored)
			if got := rig.api.claim(rig.token(architect)); got.State != string(supervise.StateSuspended) || got.SuspendedBy != string(supervise.SuspendedByDaemon) {
				t.Fatalf("after the release the independent architect is %s by %q, want it left suspended by the daemon", got.State, got.SuspendedBy)
			}
		})
	}
	rig.kube.requireServed(t)
}
