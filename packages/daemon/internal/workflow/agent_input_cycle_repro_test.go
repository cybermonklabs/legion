package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The agent/input cycle: a task's implementer and a tester of that task's work share
// the agent key k. A reviewer sends the input u back to its implementation while the tester w
// still runs on k; u waits for k, and w cannot report on u while u runs. These tests start with
// a registered plan and real completions, through the engine's own return (review.go, then the
// fact's settle, which hands u's busy start to the core). The control changes only u's key: on
// another key, u starts at once and w keeps its run.
//
// x is a reviewer on key y, not a tester: two testers on different keys collide on ClaimAgent
// "tester" (agent_wait.go, agentsMatch on ClaimAgent), because a cross-role tester step falls back
// to the step role's canonical claim. A reviewer's ClaimAgent is "reviewer", which does not collide
// with the cross-role tester's "tester". A reviewer's report needs a GitHub review decision
// (changes_requested) to return the work it reviewed.
func TestAgentInputCycleSharedKey(t *testing.T) {
	t.Parallel()
	agentInputCycle(t, "k", true)
}

func TestAgentInputCycleSeparateKey(t *testing.T) {
	t.Parallel()
	agentInputCycle(t, "free", false)
}

// queuedJoinsOf is each join of task the outbox holds at attempt (no ancestry read), oldest first.
func queuedJoinsOf(t *testing.T, pool *pgxpool.Pool, key, task string, attempt int) []record.TaskBranch {
	t.Helper()
	var joins []record.TaskBranch
	for _, row := range issueOutboxOf(t, pool, key, string(record.OutboxKindTaskBranch)) {
		payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row.id, Kind: record.OutboxKindTaskBranch, Issue: key, Payload: row.payload})
		if err != nil {
			t.Fatal(err)
		}
		if join := payload.(record.TaskBranch); !join.ReadAttestations && join.Task == task && join.Attempt == attempt {
			joins = append(joins, join)
		}
	}
	return joins
}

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

	// x's reviewer requests changes on x's own pull request, then submits its report failing u.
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
	assertTask(t, after, "u", record.TaskRunning, stepPlace(1))
	assertWaits(t, after, "u", stepPlace(1), record.StepWaitNone)
	assertWaits(t, after, "x", stepPlace(1), record.StepWaitAttestation)
	if shared {
		assertWaits(t, after, "w", stepPlace(1), record.StepWaitJoin)
		if run := taskRoleRun(t, pool, engine, root.Key, "w", claim.RoleTester); run.Mark != record.RunEnded || run.Ref != wRun.Ref {
			t.Fatalf("w's stale run = %+v, want its original run %+v ended", run, wRun)
		}
		if got, want := after["w"].JoinAttempt, before["w"].JoinAttempt+1; got != want {
			t.Fatalf("w's join attempt after the release = %d, want %d: one rejoin", got, want)
		}
		if joins := queuedJoinsOf(t, pool, root.Key, "w", after["w"].JoinAttempt); len(joins) != 1 {
			t.Fatalf("w's queued joins at attempt %d = %+v, want one", after["w"].JoinAttempt, joins)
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
	if !shared {
		return
	}
	// The freed tester rejoins: the join the release queued runs now that u passed again, reads
	// u's corrected head, and w's report on it is taken.
	w := tasksOf(t, pool, engine, root.Key)["w"]
	if w.StepWait != record.StepWaitJoin || w.JoinAttempt != after["w"].JoinAttempt {
		t.Fatalf("w after u passed = %+v, want it still waiting for the join the release queued", w)
	}
	wPR := pullRequestsOf(t, pool, root.Key)[44]
	wPR.HeadSHA = "fixed-w"
	seedPR(t, pool, wPR)
	joinEnds(t, pool, engine, root.Key, "w")
	if w := tasksOf(t, pool, engine, root.Key)["w"]; w.JoinedInputs["u"] != "fixed-u" {
		t.Fatalf("w after its join = %+v, want it joined at u's corrected head fixed-u", w)
	}
	resumed := deliverStart(t, pool, root.Key, "w", claim.RoleTester)
	passed := completedBy(t, root.Key, claim.RoleTester, "k", "w", "pass")
	passed.Claim, passed.Commit = startClaim(t, root.Key, resumed), "fixed-w"
	passed.Entry = taskRoleRun(t, pool, engine, root.Key, "w", claim.RoleTester).Entry.Entry
	mustTake(t, "w reports on the corrected input", completeRaw(t, pool, engine, "w-passed", passed))
	if w := tasksOf(t, pool, engine, root.Key)["w"]; w.State != record.TaskPassed && w.State != record.TaskDone {
		t.Fatalf("w after its new report = %+v, want its attestation taken", w)
	}
}

// A tester on the returned input's agent that attests another input is no stale run of that
// input: the settle ends nothing, the returned input waits for the agent, and the tester's report
// on its own input is taken and frees the agent, which then starts the input. The plan is the
// cycle's with w testing v, which implements on its own key kv, in place of u.
func TestAgentInputCycleOtherInputKeepsTheTester(t *testing.T) {
	t.Parallel()
	pool, engine := attestationPool(t), returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	given := ownersPlan(t, root.Key, root.Generation, 1,
		plan.Task{ID: "u", Text: "Implement u.", Steps: []plan.Step{{Role: "implementer", Key: "k"}}},
		plan.Task{ID: "v", Text: "Implement v.", Steps: []plan.Step{{Role: "implementer", Key: "kv"}}},
		plan.Task{ID: "w", Text: "Test v.", Needs: []string{"v"}, Steps: []plan.Step{{Role: "tester", Key: "k"}}},
		plan.Task{ID: "x", Text: "Review u.", Needs: []string{"u"}, Steps: []plan.Step{{Role: "reviewer", Key: "y"}}},
		plan.Task{ID: "z", Text: "Finish.", Needs: []string{"w", "x"}, Steps: []plan.Step{{Role: "reviewer", Key: "z"}}},
	)
	if refusals := plan.Refusals(given.Plan, record.BuiltinDeployment); len(refusals) != 0 {
		t.Fatalf("intake refuses the plan: %+v", refusals)
	}
	mustTake(t, "the owner's plan", applyFactsRaw(t, pool, engine)(planID(root.Key, root.Generation, 1), given))
	firstStep(t, pool, engine, root.Key)
	assertAttestationRun(t, pool, root.Key, root.Generation)
	// u works on the root's pull request (42, at head); v on a pull request of its own branch, at head-v.
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 47,
		Branch: "legion/" + root.Key + ".v", HeadSHA: "head-v", Failing: []string{}})
	for _, task := range []struct {
		id, head string
		key      claim.Agent
	}{{"u", "head", "k"}, {"v", "head-v", "kv"}} {
		start := deliverStart(t, pool, root.Key, task.id, claim.RoleImplementer)
		done := completedBy(t, root.Key, claim.RoleImplementer, task.key, task.id, "")
		done.Claim, done.Commit = startClaim(t, root.Key, start), task.head
		done.Entry = taskRoleRun(t, pool, engine, root.Key, task.id, claim.RoleImplementer).Entry.Entry
		mustTake(t, task.id+"'s implementation", complete(t, pool, engine, "implemented-"+task.id, done))
	}
	before := tasksOf(t, pool, engine, root.Key)
	assertTask(t, before, "u", record.TaskPassed, stepPlace(1))
	assertTask(t, before, "v", record.TaskPassed, stepPlace(1))
	seedTaskPRs(t, pool, root.Key, "w", "x")
	wStart := deliverStart(t, pool, root.Key, "w", claim.RoleTester)
	xStart := deliverStart(t, pool, root.Key, "x", claim.RoleReviewer)
	wRun := taskRoleRun(t, pool, engine, root.Key, "w", claim.RoleTester)

	xPR := pullRequestsOf(t, pool, root.Key)[45]
	apply := applyFactsRaw(t, pool, engine)
	mustTake(t, "x's review rejection", apply("x-rejection", intake.PullRequestReview{
		Repo: xPR.Repo, Number: xPR.Number, State: "changes_requested",
		CommitID: "head-x", HeadSHA: "head-x", Author: "reviewer-app", AuthorCanWrite: true,
		Body: "u fails"}))
	failed := completedBy(t, root.Key, claim.RoleReviewer, "reviewer", "x", "fail")
	failed.Claim, failed.FailedTasks, failed.Commit = startClaim(t, root.Key, xStart), []string{"u"}, "head-x"
	failed.Entry = taskRoleRun(t, pool, engine, root.Key, "x", claim.RoleReviewer).Entry.Entry
	mustTake(t, "x fails u", completeRaw(t, pool, engine, "x-fails-u", failed))
	after := tasksOf(t, pool, engine, root.Key)
	assertWaits(t, after, "u", stepPlace(1), record.StepWaitAgent)
	assertWaits(t, after, "w", stepPlace(1), record.StepWaitNone)
	if after["w"].JoinAttempt != before["w"].JoinAttempt {
		t.Fatalf("w's join attempt after u's return = %d, want %d: no rejoin", after["w"].JoinAttempt, before["w"].JoinAttempt)
	}
	if run := taskRoleRun(t, pool, engine, root.Key, "w", claim.RoleTester); run.Mark != record.RunOpen || run.Ref != wRun.Ref {
		t.Fatalf("w's run after u's return = %+v, want its original run %+v still open", run, wRun)
	}
	if starts := taskStarts(t, pool, root.Key, "u"); len(starts) != 0 {
		t.Fatalf("u's starts while w holds k = %+v, want none", starts)
	}

	passed := completedBy(t, root.Key, claim.RoleTester, "k", "w", "pass")
	passed.Claim = startClaim(t, root.Key, wStart)
	passed.Entry = wRun.Entry.Entry
	mustTake(t, "w reports on v", completeRaw(t, pool, engine, "w-passed", passed))
	if w := tasksOf(t, pool, engine, root.Key)["w"]; w.State != record.TaskPassed && w.State != record.TaskDone {
		t.Fatalf("w after its report on v = %+v, want its attestation taken", w)
	}
	if starts := taskStarts(t, pool, root.Key, "u"); len(starts) != 1 {
		t.Fatalf("u's starts once w ended = %+v, want one", starts)
	}
}
