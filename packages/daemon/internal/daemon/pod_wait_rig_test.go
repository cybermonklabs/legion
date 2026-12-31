package daemon

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const podWaitRigRole = claim.Role("checker")

func (r *idleWakeRig) defineChecker(issue idleRigIssue) {
	r.t.Helper()
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		version := record.PlanVersion{Issue: issue.key, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: r.roleToken(issue, claim.RoleArchitect), GivenAt: time.Now().UTC()}
		task := record.PlanTask{Issue: issue.key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Make the change, then check it.",
			State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}}
		steps := []record.PlanStep{
			{Issue: issue.key, Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: "implementation"},
			{Issue: issue.key, Generation: 1, Task: "a", Position: 2, Role: string(podWaitRigRole), Type: "testing"},
		}
		if err := seedRunningPlan(ctx, tx, r.records, version, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps), nil,
			map[string]claim.Token{"a": r.roleToken(issue, claim.RoleImplementer)}); err != nil {
			return err
		}
		return r.records.PutPlanRoles(ctx, tx, issue.key, 1, 1, []record.PlanRole{{Issue: issue.key, Generation: 1, PlanVersion: 1,
			Role: string(podWaitRigRole), Type: "testing", Prompt: "You are the checker of " + issue.key + ". Check the work, then report pass or fail."}})
	}); err != nil {
		r.t.Fatalf("give %s the plan that names the checker: %v", issue.key, err)
	}
	r.restart()
}

// defineCheckerOverAStoppedRole gives issue the plan that names the checker and leaves its role stopped over the pod
// the role ran in. An operator's stop holds across the restart that defineChecker makes: it writes the claim's stop
// mark (supervise/end.go:191-194), and while that mark holds the boot starts no process for the claim
// (supervise/end.go:237-247; daemon/task_launch.go:448-453; spec R36, "No older queued start, wait or retry starts
// stopped work"), as TestAnOperatorsStopOfASlottedWorkerKeepsItsSlotForItsNextStart checks: no start after the
// restart, and a start after the operator's retry. So the operator retries the role, which lifts the mark, and the rig
// waits until the role runs before it stops the role again.
func (r *idleWakeRig) defineCheckerOverAStoppedRole(issue idleRigIssue) {
	r.t.Helper()
	r.defineChecker(issue)
	token := r.token(issue)
	if status, body := r.api.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", nil, true); status/100 != 2 {
		r.t.Fatalf("the operator's retry of %s after the restart = %d %s", token, status, body)
	}
	idleRigEventually(r.t, "the operator's retry to start the stopped role of "+issue.key+" again after the restart", func() bool {
		return idleRigWorking(r.api.claim(token))
	})
	r.stopRole(issue)
}

func (r *idleWakeRig) startChecker(issue idleRigIssue) {
	r.t.Helper()
	enqueueOutbox(r.t, r.pool, r.records, mustOutboxRow(r.t, issue.key, record.SuperviseRequest{
		Op: "start", Tree: issue.key, Role: podWaitRigRole, Generation: 1, Task: "Check " + issue.key + ".",
	}, time.Now().UTC()))
}

func (r *idleWakeRig) startWaitsForPod(issue idleRigIssue) []string {
	r.t.Helper()
	var roles []string
	for _, start := range r.api.state().Issues[issue.key].StartWaitsForPod {
		roles = append(roles, string(start.Role))
	}
	return roles
}

func (r *idleWakeRig) claimOf(issue idleRigIssue, role claim.Role) bool {
	r.t.Helper()
	token := r.roleToken(issue, role)
	return slices.ContainsFunc(r.api.claims(), func(c api.OperatorClaim) bool { return string(c.Token) == string(token) })
}

func (r *idleWakeRig) podUID(issue idleRigIssue) string {
	pod, _ := r.kube.controllerSandboxPodOf(issue.pod)
	return pod.uid
}

func (r *idleWakeRig) livePodUID(issue idleRigIssue) string {
	r.t.Helper()
	uid := r.podUID(issue)
	if uid == "" {
		r.t.Fatalf("the pod of %s reads no uid, want the live pod that later reads are compared with", issue.key)
	}
	return uid
}

func (r *idleWakeRig) checkerStartTried(issue idleRigIssue) bool {
	r.t.Helper()
	var untried bool
	if err := r.pool.QueryRow(context.Background(), `select exists (select 1 from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = $2 and attempts = 0)`, issue.key, string(podWaitRigRole)).Scan(&untried); err != nil {
		r.t.Fatal(err)
	}
	return !untried
}

func TestAPodBuiltBeforeARoleIsKeptWhileItsStartWaits(t *testing.T) {
	t.Parallel()
	kept := func(t *testing.T, rig *idleWakeRig, issue idleRigIssue, uid string) {
		t.Helper()
		for tick := range 3 {
			var now string
			var names []string
			var claimed bool
			testwait.Holds(2*idleRigTick, testwait.Poll, func() bool {
				now = rig.podUID(issue)
				names = rig.startWaitsForPod(issue)
				claimed = rig.claimOf(issue, podWaitRigRole)
				return now != uid || !slices.Contains(names, string(podWaitRigRole)) || claimed
			})
			if now != uid {
				t.Errorf("tick %d: the pod of %s is %q, want the pod %q kept", tick, issue.key, now, uid)
			}
			if !slices.Contains(names, string(podWaitRigRole)) {
				t.Errorf("tick %d: the served issue %s names %v as waiting for its pod, want the checker", tick, issue.key, names)
			}
			if claimed {
				t.Errorf("tick %d: a claim of the checker on %s exists, want none while its start waits", tick, issue.key)
			}
		}
	}

	t.Run("AStoppedRolesWorkStaysWhileTheStartWaits", func(t *testing.T) {
		rig := newIdleWakeRig(t, nil, "a")
		issue := rig.issue("a")
		rig.stopRole(issue)
		uid := rig.livePodUID(issue)
		rig.defineCheckerOverAStoppedRole(issue)
		rig.startChecker(issue)
		idleRigEventually(t, "the first try of the checker's start on "+issue.key, func() bool {
			return rig.checkerStartTried(issue)
		})
		kept(t, rig, issue, uid)
	})
}
