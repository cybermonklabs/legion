package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A plan of two tasks of the top level that do not need each other merges each task by itself,
// and the issue is done after both merges (the spec's check v-merge; R22). Tasks a and b of
// LEGION-208 run at one time, each at its retro: a's pull request is #42 on the issue's branch and
// b's is #45 on legion/LEGION-208.b. Each retro's completion moves its own task into its merge,
// and b's merge waits for the issue's one merger while a's merge holds it. The merge of #42 ends a
// alone and hands the merger on to b's merge: b stays at its merge with #45 open and no close of
// it queued, the
// issue stays in merging, out of verifying and not done, with no merge snapshot and no production
// check. The merge of #45 is the issue's last and moves it into verifying, and the read of its
// checks opens the production check of each of the two merges.
//
// The fault it catches is a first merge of several taken as the issue's last (its control:
// plan.MergeStep answering Last for every merge it takes, under which the merge of #42 writes the
// issue's merge snapshot), and a close that reads the merge of one task
// alone (its control: mergesOfRun without the own merge of each task that merges, under which the
// read opens the check of #45 alone), and two merges given to the one merger at once, the second
// replacing the first's start (its control: stepAgentsAt reserving no agent for a merge, under
// which b's merge waits for nothing).
func TestEachOfTwoTopLevelTasksMergesByItselfAndTheIssueClosesAfterBoth(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	pool := migratedPool(t)
	engine := returnEngine()
	clock := &checkClock{now: stepClock}
	engine.cfg.Clock, engine.cfg.ProductionCheckRole, engine.cfg.ProductionCheckBound = clock.Now, claim.RoleTester, checkBound
	root := stepRoot(t, pool, phase.Retro)
	retro := record.TaskPlace{Kind: record.PlaceRetro}
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskRunning, place: retro},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskRunning, place: retro})
	seedTaskBranch(t, pool, key, "a", claim.IssueBranch(key))
	seedTaskBranch(t, pool, key, "b", "legion/LEGION-208.b")
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "sjawhar/legion", Number: 45,
		Branch: "legion/LEGION-208.b", HeadSHA: "head-b", Failing: []string{}})
	apply := applyFacts(t, pool, engine)

	merge := record.TaskPlace{Kind: record.PlaceMerge}
	taskMoves(t, pool, engine, key, "a", TriggerRetroCompleted, "")
	taskMoves(t, pool, engine, key, "b", TriggerRetroCompleted, "")
	tasks := tasksOf(t, pool, engine, key)
	assertTask(t, tasks, "a", record.TaskRunning, merge)
	assertTask(t, tasks, "b", record.TaskRunning, merge)
	if wait := tasks["b"].StepWait; wait != record.StepWaitAgent {
		t.Fatalf("while a's merge runs, b's merge waits for %q, want %q: the issue has one merger", wait, record.StepWaitAgent)
	}

	clock.now = clock.now.Add(time.Minute)
	mergeA := intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-a", HeadSHA: "head", MergedAt: clock.now}
	mustSpend(t, "the merge of #42", apply("merged-42", mergeA))
	tasks = tasksOf(t, pool, engine, key)
	assertTask(t, tasks, "a", record.TaskDone, merge)
	assertTask(t, tasks, "b", record.TaskRunning, merge)
	if wait := tasks["b"].StepWait; wait != record.StepWaitNone {
		t.Fatalf("after a's merge, b's merge waits for %q, want nothing: a's merge freed the merger", wait)
	}
	stillOpen(t, pool, key, phase.Merging, "the merge of #42, b's merge still to come")
	if issue := storedIssue(t, pool, key); issue.Status == "testing" || issue.Merge.Merged() {
		t.Fatalf("after the merge of #42 %s holds status %s and merge snapshot %+v, want neither the status testing nor a snapshot: b's merge is still to come",
			key, issue.Status, issue.Merge)
	}
	if closes := issueOutboxOf(t, pool, key, string(record.OutboxKindTaskPullRequestsClose)); len(closes) != 0 {
		t.Fatalf("after the merge of #42 %s queued %d close(s) of task pull requests, want none: b's #45 is the work of a task that merges by itself", key, len(closes))
	}
	if check := productionCheck(t, pool, key); check != nil {
		t.Fatalf("after the merge of #42 the check of %s = %+v, want none while b's merge is still to come", key, check)
	}
	if prs := pullRequestsOf(t, pool, key); prs[45].State != record.PullRequestOpen {
		t.Fatalf("after the merge of #42 #45 is %s, want open", prs[45].State)
	}

	clock.now = clock.now.Add(time.Minute)
	mergeB := intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 45, MergeSHA: "merge-b", HeadSHA: "head-b", MergedAt: clock.now}
	mustSpend(t, "the merge of #45", apply("merged-45", mergeB))
	assertTask(t, tasksOf(t, pool, engine, key), "b", record.TaskDone, merge)
	closedDone(t, pool, key, "the merge of #45, the issue's last")
	readTheChecks(t, pool, apply, key)
	checks := checkOfEachMerge(t, pool, key, "the read of the checks after both merges",
		record.Merge{Repo: "sjawhar/legion", Number: 42, SHA: "merge-a"}, record.Merge{Repo: "sjawhar/legion", Number: 45, SHA: "merge-b"})
	for at, task := range []string{"a", "b"} {
		if check := checks[at]; !check.Open() || check.Task != task {
			t.Fatalf("after both merges the check of #%d = %+v, want it open and recording task %s, whose own merge it is", check.Number, check, task)
		}
	}
}
