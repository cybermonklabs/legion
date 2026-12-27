package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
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

func (r *idleWakeRig) defineCheckerOverAStoppedRole(issue idleRigIssue) {
	r.t.Helper()
	r.defineChecker(issue)
	idleRigEventually(r.t, "the restarted daemon's boot to start the stopped role of "+issue.key+" again", func() bool {
		return idleRigWorking(r.api.claim(r.token(issue)))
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

func TestTheStartOfARoleItsPodWasBuiltWithoutReplacesThePod(t *testing.T) {
	t.Parallel()
	rig := newIdleWakeRig(t, nil, "a")
	issue := rig.issue("a")
	rig.stopRole(issue)
	uid := rig.livePodUID(issue)
	rig.defineCheckerOverAStoppedRole(issue)
	rig.startChecker(issue)
	idleRigEventually(t, "the checker's start on "+issue.key+" to replace the pod "+uid, func() bool {
		return rig.claimOf(issue, podWaitRigRole) && rig.podUID(issue) != "" && rig.podUID(issue) != uid
	})
	if names := rig.startWaitsForPod(issue); len(names) != 0 {
		t.Errorf("the served issue %s names %v as starts that wait for its pod, want none: the start replaced it", issue.key, names)
	}
}
