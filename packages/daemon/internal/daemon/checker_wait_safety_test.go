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
// another role's turn and for unpushed work, in each standing. A verifying issue keeps its pod
// through all of it. The pod of a closed root and of a lingering tree is the lifecycle pass's to
// close between looks, so a suspension the operator or the controller holds over that other role
// keeps the pod too, until its holder resumes the role. Once nothing holds that pod, the pass
// closes it: the checker is suspended `released` and the other role for the daemon.
func TestAWaitingCheckerKeepsUnpushedWorkAndAnotherActiveRolesPod(t *testing.T) {
	t.Parallel()
	names := []string{"verifying", "closed-root", "lingering", "closed-root-controller", "lingering-controller"}
	plans := map[string]idleRigPlan{}
	for _, name := range names {
		plans[name] = idleRigPlan{TakeTurn: true, ExitsAsReleasedInProduction: true}
	}
	// Each case starts an independent architect beside the checker in the checker's live pod. The
	// pod's start gate holds that second start until the checker's session load settles, a timer
	// stillClock never fires, so supervision runs on the real clock, as in the independent-hold proof.
	rig := newIdleWakeRigWith(t, idleRigOptions{Clock: &checkerWaitClock{base: supervise.RealClock{}}, Prepared: func(r *idleWakeRig) {
		r.cfg.Projects[r.cfg.Project] = config.Project{ProductionCheck: claim.RoleImplementer}
	}}, plans, names...)
	for _, issue := range rig.issues {
		t.Run(issue.name, func(t *testing.T) {
			standing := checkerWaitStandingOf(issue.name)
			closes := standing != "verifying"
			holder := supervise.SuspendedByOperator
			if strings.HasSuffix(issue.name, "-controller") {
				holder = supervise.SuspendedByController
			}
			// kept proves what keeps the pod at a stage: the lifecycle pass's hold of it under
			// reason where the pass would close it, and the pass leaving it in verifying.
			kept := func(reason string) {
				t.Helper()
				if closes {
					checkerWaitHeld(t, rig, issue, reason)
				} else {
					checkerWaitKept(t, rig, issue)
				}
			}
			architect := checkerWaitStartArchitect(t, rig, issue)
			rig.agents.setPlan(issue.key, string(claim.RoleArchitect), idleRigPlan{TakeTurn: true, HoldTurn: true})
			rig.deliver(architect, "Keep this independent role turn active until the proof releases it.")
			idleRigEventually(t, "the independent architect turn to start", func() bool {
				return rig.api.claim(rig.token(architect)).State == string(supervise.StateWorking)
			})
			checkerWaitStanding(t, rig, issue, standing)
			check := checkerWaitOpen(t, rig, issue, 1)
			wake := time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)
			checkerWaitReport(t, rig, issue, check, "pending", &wake)
			kept("in_turn")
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
			// A suspension that holds keeps the pod of a closed issue, though the checker's
			// workspace holds nothing unpushed yet.
			kept("unowned_operator_suspended")
			if !rig.kube.pod(issue.pod) || rig.kube.sandbox(issue.pod) == nil {
				t.Fatalf("the lifecycle pass took a pod the %s's suspension holds", holder)
			}
			rig.agents.setPlan(issue.key, string(issue.role), idleRigPlan{TakeTurn: true, Unpushed: true, ExitsAsReleasedInProduction: true})
			if closes {
				// The holder lifts its hold by resuming the architect into the pod that is still
				// there. The architect's read of the workspace every role of the pod shares finds
				// the checker's unpushed work too.
				rig.agents.setPlan(issue.key, string(claim.RoleArchitect), idleRigPlan{TakeTurn: true, Unpushed: true})
				checkerWaitHolderAsks(t, rig, architect, holder, "resume")
				idleRigEventually(t, "the architect its holder resumed to run again", func() bool {
					return idleRigWorking(rig.api.claim(rig.token(architect)).State)
				})
			}
			kept("unpushed_work")
			if !rig.kube.pod(issue.pod) || rig.kube.sandbox(issue.pod) == nil {
				t.Fatal("an unpushed workspace lost its pod or Sandbox")
			}
			snapshot := readCheckOpenedAt(t, rig.pool, rig.records, check)
			stored := *readIssue(t, rig.pool, issue.key)
			rig.agents.setPlan(issue.key, string(issue.role), idleRigPlan{TakeTurn: true, ExitsAsReleasedInProduction: true})
			if closes {
				rig.agents.setPlan(issue.key, string(claim.RoleArchitect), idleRigPlan{TakeTurn: true})
			}
			before := len(rig.agents.role(issue.key, string(issue.role)).Turns)
			rig.deliver(issue, "The workspace is pushed. Finish this turn so the workspace is checked again.")
			idleRigEventually(t, "the turn clearing the workspace decline", func() bool {
				return len(rig.agents.role(issue.key, string(issue.role)).Turns) >= before+2
			})
			if closes {
				checkerWaitClosed(t, rig, issue)
			} else {
				checkerWaitKept(t, rig, issue)
			}
			checkerWaitUnchanged(t, rig, snapshot, stored)
			// The close suspends every live claim of the pod but the check's own worker for the
			// daemon. A verifying issue keeps its pod, and the holder's suspension stands.
			got, want := rig.api.claim(rig.token(architect)), holder
			if closes {
				want = supervise.SuspendedByDaemon
			}
			if got.State != string(supervise.StateSuspended) || got.SuspendedBy != string(want) {
				t.Fatalf("at the end the independent architect is %s by %q, want suspended by %s", got.State, got.SuspendedBy, want)
			}
		})
	}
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
