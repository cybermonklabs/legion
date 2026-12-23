package daemon

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// TestAWaitingCheckerKeepsUnpushedWorkAndAnotherActiveRolesPod keeps a waiting checker's pod for
// another role's turn and for unpushed work, in a done issue and a lingering tree. A verifying
// issue keeps its pod whatever its roles do (the verifying hold). In a done issue and a lingering
// tree only the open check makes the pod the release's, so a suspension the operator or the
// controller holds over that other role keeps the pod too, until its holder resumes the role, and
// the release takes the pod after that.
func TestAWaitingCheckerKeepsUnpushedWorkAndAnotherActiveRolesPod(t *testing.T) {
	t.Parallel()
	names := []string{"verifying", "done", "lingering", "done-controller", "lingering-controller"}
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
	// The cases use separate pods and issue records. Start their real session-load
	// waits together and finish every case before checking the shared rig.
	run, wait := subtestsAtOnce(t)
	for _, issue := range rig.issues {
		run(issue.name, func(t *testing.T) {
			standing, by, _ := strings.Cut(issue.name, "-")
			holder := supervise.SuspendedByOperator
			if by == "controller" {
				holder = supervise.SuspendedByController
			}
			architect := rig.startArchitect(issue)
			rig.agents.setPlan(issue.key, string(claim.RoleArchitect), idleRigPlan{TakeTurn: true, HoldTurn: true})
			rig.deliver(architect, "Keep this independent role turn active until the proof releases it.")
			idleRigEventually(t, "the independent architect turn to start", func() bool {
				return rig.api.claim(rig.token(architect)).State == string(supervise.StateWorking)
			})
			checkerWaitStanding(t, rig, issue, standing)
			check := checkerWaitOpen(t, rig, issue, 1)
			wake := time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)
			checkerWaitReport(t, rig, issue, check, "pending", &wake)
			if standing == "verifying" {
				// The verifying hold comes before every hold below, so the release reaches
				// neither the other role's turn nor the checker's workspace.
				checkerWaitHeld(t, rig, issue, "verifying")
				if !rig.kube.pod(issue.pod) || rig.kube.sandbox(issue.pod) == nil {
					t.Fatal("the checker's wait freed a verifying issue's pod")
				}
				rig.agents.setPlan(issue.key, string(claim.RoleArchitect), idleRigPlan{TakeTurn: true})
				idleRigEventually(t, "the independent architect turn to finish", func() bool {
					return rig.api.claim(rig.token(architect)).State == string(supervise.StateIdle)
				})
				return
			}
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
			checkerWaitHolderAsks(t, rig, architect, holder, "suspend")
			checkerWaitState(t, rig, architect, supervise.StateSuspended, holder)
			// Only the open check makes this pod the release's, and a suspension that holds keeps
			// it, as the close of a left pod keeps it, though the checker's workspace holds nothing
			// unpushed yet.
			checkerWaitHeld(t, rig, issue, "unowned_operator_suspended")
			if !rig.kube.pod(issue.pod) || rig.kube.sandbox(issue.pod) == nil {
				t.Fatalf("the waiting checker's release took a pod the %s's suspension holds", holder)
			}
			rig.agents.setPlan(issue.key, string(issue.role), idleRigPlan{TakeTurn: true, WorkspaceChanged: true, ExitsAsReleasedInProduction: true})
			// The holder lifts its hold by resuming the architect into the pod that is still
			// there. The architect's read of the workspace every role of the pod shares finds the
			// checker's unpushed work too.
			rig.agents.setPlan(issue.key, string(claim.RoleArchitect), idleRigPlan{TakeTurn: true, WorkspaceChanged: true})
			checkerWaitHolderAsks(t, rig, architect, holder, "resume")
			idleRigEventually(t, "the architect its holder resumed to run again", func() bool {
				return idleRigWorking(rig.api.claim(rig.token(architect)).State)
			})
			checkerWaitHeld(t, rig, issue, "unpushed_work")
			if !rig.kube.pod(issue.pod) || rig.kube.sandbox(issue.pod) == nil {
				t.Fatal("an unpushed workspace lost its pod or Sandbox")
			}
			snapshot := readCheckOpenedAt(t, rig.pool, rig.records, check)
			stored := *readIssue(t, rig.pool, issue.key)
			rig.agents.setPlan(issue.key, string(issue.role), idleRigPlan{TakeTurn: true, ExitsAsReleasedInProduction: true})
			rig.agents.setPlan(issue.key, string(claim.RoleArchitect), idleRigPlan{TakeTurn: true})
			before := len(rig.agents.role(issue.key, string(issue.role)).Turns)
			rig.deliver(issue, "The workspace is pushed. Finish this turn so the workspace is checked again.")
			idleRigEventually(t, "the turn clearing the workspace decline", func() bool {
				return len(rig.agents.role(issue.key, string(issue.role)).Turns) >= before+2
			})
			rig.awaitReleased(issue)
			checkerWaitUnchanged(t, rig, snapshot, stored)
			// The holder's resume lifted that suspension, and the release then took the architect
			// with the pod.
			got := rig.api.claim(rig.token(architect))
			if got.State != string(supervise.StateSuspended) || got.SuspendedBy != string(supervise.SuspendedByReleased) {
				t.Fatalf("after the release the independent architect is %s by %q, want suspended by %s", got.State, got.SuspendedBy, supervise.SuspendedByReleased)
			}
		})
	}
	wait()
	rig.kube.requireServed(t)
}

// checkerWaitHolderAsks asks op, "suspend" or "resume", of role's claim as holder asks it: the
// operator through its claim route, or the controller through its agent door with a controller
// grant the operator's bearer mints, as the controller case of the independent-hold proof asks.
func checkerWaitHolderAsks(t *testing.T, r *idleWakeRig, role idleRigIssue, holder supervise.SuspendSource, op string) {
	t.Helper()
	if holder == supervise.SuspendedByOperator {
		checkerWaitOperator(t, r, role, op)
		return
	}
	status, body := r.api.request(http.MethodPost, "/legion/v1/grants", map[string]any{}, true)
	if status != http.StatusOK {
		t.Fatalf("controller grant = %d %s", status, body)
	}
	var grant api.GrantResponse
	if err := json.Unmarshal(body, &grant); err != nil {
		t.Fatal(err)
	}
	status, body = r.api.request(http.MethodPost, "/legion/v1/agents/"+op,
		api.ClaimRequest{GrantID: grant.GrantID, Issue: role.key, Role: string(role.role)}, false)
	if status != http.StatusOK && status != http.StatusAccepted {
		t.Fatalf("controller %s of %s's %s = %d %s", op, role.key, role.role, status, body)
	}
}
