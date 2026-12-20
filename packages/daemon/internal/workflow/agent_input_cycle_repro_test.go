package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// These tests start with a registered plan and real completions. Their control changes only
// the implementation agent's key: if the tester holding k causes the wait, freeing k lets u run.
//
// x is a reviewer on key y, not a tester: two testers on different keys collide on ClaimAgent
// "tester" (agent_wait.go:26, agentsMatch on ClaimAgent), because a cross-role tester step
// falls back to the step role's canonical claim. A reviewer's ClaimAgent is "reviewer", which
// does not collide with the cross-role tester's "tester". A reviewer's report needs a GitHub
// review decision (changes_requested) to trigger returnWork (review.go:331-337).
func TestAgentInputCycleSharedKey(t *testing.T)   { agentInputCycle(t, "k", true) }
func TestAgentInputCycleSeparateKey(t *testing.T) { agentInputCycle(t, "free", false) }

func agentInputCycle(t *testing.T, implementerKey string, shared bool) {
	t.Helper()
	pool, engine := attestationPool(t), returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	given := ownersPlan(t, root.Key, root.Generation, 1,
		plan.Task{ID: "u", Text: "Implement u.", Steps: []plan.Step{{Role: "implementer", Key: implementerKey}}},
		plan.Task{ID: "w", Text: "Test u.", Needs: []string{"u"}, Steps: []plan.Step{{Role: "tester", Key: "k"}}},
		plan.Task{ID: "x", Text: "Review u.", Needs: []string{"u"}, Steps: []plan.Step{{Role: "reviewer", Key: "y"}}},
		plan.Task{ID: "z", Text: "Finish.", Needs: []string{"w", "x"}, Steps: []plan.Step{{Role: "reviewer", Key: "z"}}},
	)
	if refusals := plan.Refusals(given.Plan, record.BuiltinDeployment); len(refusals) != 0 {
		t.Fatalf("intake refuses the plan: %+v", refusals)
	}
	mustTake(t, "the owner's plan", applyFactsRaw(t, pool, engine)(planID(root.Key, root.Generation, 1), given))
	firstStep(t, pool, engine, root.Key)
	assertAttestationRun(t, pool, root.Key, root.Generation)
	assertWaits(t, tasksOf(t, pool, engine, root.Key), "u", stepPlace(1), record.StepWaitNone)
	uStart := deliverStart(t, pool, root.Key, "u", claim.RoleImplementer)

	implemented := completedBy(t, root.Key, claim.RoleImplementer, claim.Agent(implementerKey), "u", "")
	implemented.Claim = startClaim(t, root.Key, uStart)
	implemented.Commit = "head"
	implemented.Entry = taskRoleRun(t, pool, engine, root.Key, "u", claim.RoleImplementer).Entry.Entry
	mustTake(t, "u's implementation", complete(t, pool, engine, "implemented-u", implemented))
	before := tasksOf(t, pool, engine, root.Key)
	assertTask(t, before, "u", record.TaskPassed, stepPlace(1))
	assertWaits(t, before, "w", stepPlace(1), record.StepWaitNone)
	assertWaits(t, before, "x", stepPlace(1), record.StepWaitNone)
	seedTaskPRs(t, pool, root.Key, "w", "x")
	wStart := deliverStart(t, pool, root.Key, "w", claim.RoleTester)
	xStart := deliverStart(t, pool, root.Key, "x", claim.RoleReviewer)
	wRun := taskRoleRun(t, pool, engine, root.Key, "w", claim.RoleTester)
	if wRun.Mark != record.RunOpen || wRun.Claim != startClaim(t, root.Key, wStart) {
		t.Fatalf("w's run = %+v, want its tester's open run", wRun)
	}

	// x's reviewer requests changes on u's PR, then submits its report failing u.
	xPR := pullRequestsOf(t, pool, root.Key)[45]
	apply := applyFactsRaw(t, pool, engine)
	mustTake(t, "x's review rejection", apply("x-rejection", intake.PullRequestReview{
		Repo: xPR.Repo, Number: xPR.Number, State: "changes_requested",
		CommitID: "head-x", HeadSHA: "head-x", Author: "reviewer-app", AuthorCanWrite: true,
		Body: "u fails"}))
	failed := completedBy(t, root.Key, claim.RoleReviewer, "reviewer", "x", "fail")
	failed.Claim = startClaim(t, root.Key, xStart)
	failed.FailedTasks = []string{"u"}
	failed.Commit = "head-x"
	failed.Entry = taskRoleRun(t, pool, engine, root.Key, "x", claim.RoleReviewer).Entry.Entry
	mustTake(t, "x fails u", completeRaw(t, pool, engine, "x-fails-u", failed))
	after := tasksOf(t, pool, engine, root.Key)
	t.Logf("after x fails u: u=%+v w=%+v x=%+v", after["u"], after["w"], after["x"])
	assertTask(t, after, "u", record.TaskRunning, stepPlace(1))
	assertWaits(t, after, "u", stepPlace(1), record.StepWaitNone)
	assertWaits(t, after, "x", stepPlace(1), record.StepWaitAttestation)
	if shared {
		assertWaits(t, after, "w", stepPlace(1), record.StepWaitJoin)
		if run := taskRoleRun(t, pool, engine, root.Key, "w", claim.RoleTester); run.Mark != record.RunEnded || run.Ref != wRun.Ref {
			t.Fatalf("w's stale run = %+v, want its original run %+v ended", run, wRun)
		}
	} else {
		assertWaits(t, after, "w", stepPlace(1), record.StepWaitNone)
		if run := taskRoleRun(t, pool, engine, root.Key, "w", claim.RoleTester); run.Mark != record.RunOpen || run.Ref != wRun.Ref {
			t.Fatalf("w's unrelated agent run = %+v, want its original run %+v still open", run, wRun)
		}
	}
	if starts := taskStarts(t, pool, root.Key, "u"); len(starts) != 1 {
		t.Fatalf("u's agent has %d starts, want one: %+v", len(starts), starts)
	}
	restarted := deliverStart(t, pool, root.Key, "u", claim.RoleImplementer)
	pr := pullRequestsOf(t, pool, root.Key)[42]
	mustTake(t, "u's corrected head", apply("u-push", intake.PullRequestSynchronized{
		Repo: pr.Repo, Number: pr.Number, Branch: pr.Branch, Before: pr.HeadSHA, HeadSHA: "fixed-u"}))
	fix := completedBy(t, root.Key, claim.RoleImplementer, claim.Agent(implementerKey), "u", "")
	fix.Claim, fix.Commit, fix.HandoffRecord = startClaim(t, root.Key, restarted), "fixed-u", "u-fixed"
	fix.Entry = taskRoleRun(t, pool, engine, root.Key, "u", claim.RoleImplementer).Entry.Entry
	mustTake(t, "u's corrected implementation", completeRaw(t, pool, engine, "u-fixed", fix))
	if u := tasksOf(t, pool, engine, root.Key)["u"]; u.State != record.TaskPassed || u.PassedHead != "fixed-u" {
		t.Fatalf("u after completing the correction = %+v, want passed at fixed-u", u)
	}
	if shared {
		w := tasksOf(t, pool, engine, root.Key)["w"]
		if w.StepWait != record.StepWaitJoin || w.JoinAttempt <= 1 {
			t.Fatalf("w after u passed = %+v, want a new join of fixed-u", w)
		}
		wPR := pullRequestsOf(t, pool, root.Key)[44]
		wPR.HeadSHA = "fixed-w"
		seedPR(t, pool, wPR)
		mustTake(t, "w joins the corrected input", apply("w-rejoin", intake.TaskJoined{
			Issue: root.Key, Generation: root.Generation, Task: "w", Branch: w.BranchOf(root.Key),
			Needs: w.Needs, Attempt: w.JoinAttempt, Head: "fixed-w",
			SourceHeads: map[string]string{"u": "fixed-u"}, Inputs: map[string]string{"u": "fixed-u"},
		}))
		resumed := deliverStart(t, pool, root.Key, "w", claim.RoleTester)
		passed := completedBy(t, root.Key, claim.RoleTester, "k", "w", "pass")
		passed.Claim, passed.Commit = startClaim(t, root.Key, resumed), "fixed-w"
		passed.Entry = taskRoleRun(t, pool, engine, root.Key, "w", claim.RoleTester).Entry.Entry
		mustTake(t, "w reports on the corrected input", completeRaw(t, pool, engine, "w-passed", passed))
		if w := tasksOf(t, pool, engine, root.Key)["w"]; w.State != record.TaskPassed && w.State != record.TaskDone {
			t.Fatalf("w after its new report = %+v, want its attestation taken", w)
		}
	}
}
