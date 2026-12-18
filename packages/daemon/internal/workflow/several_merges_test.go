package workflow

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// twoMerging is the root on a plan of tasks a and b, neither of which needs the other, so each
// merges by itself (R12): a stands at its merge, its pull request #42 on the issue's branch, and b
// at its implementation step, its pull request #45 open on its own branch. withC adds task c, which
// a needs and which merges by nothing but a's merge, done, its pull request #46 open on its own
// branch.
func twoMerging(t *testing.T, withC bool) (*pgxpool.Pool, func(string, intake.Fact) intake.Result) {
	t.Helper()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Merging)
	a := planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskRunning,
		place: record.TaskPlace{Kind: record.PlaceMerge}}
	tasks := []planTask{a, {id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskRunning,
		place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}}}
	numbers := map[string]int{"b": 45}
	if withC {
		tasks[0].needs = []string{"c"}
		tasks = append(tasks, planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-3"}, state: record.TaskDone})
		numbers["c"] = 46
	}
	seedTasks(t, pool, root.Key, root.Generation, tasks...)
	seedTaskBranch(t, pool, root.Key, "a", claim.IssueBranch(root.Key))
	for task, number := range numbers {
		branch := claim.IssueBranch(root.Key) + "." + task
		seedTaskBranch(t, pool, root.Key, task, branch)
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: number,
			Branch: branch, HeadSHA: "head-" + task, Failing: []string{}})
	}
	return pool, applyFacts(t, pool, noCheckEngine())
}

// taskStateIn is the state the store holds for task of key at its current generation.
func taskStateIn(t *testing.T, pool *pgxpool.Pool, key, task string) record.TaskState {
	t.Helper()
	var state record.TaskState
	if err := pool.QueryRow(t.Context(), `select state from plan_tasks where issue = $1 and task = $2
		and generation = (select generation from issues where key = $1)`, key, task).Scan(&state); err != nil {
		t.Fatalf("read the state of task %s of %s: %v", task, key, err)
	}
	return state
}

// A merge before the last of a plan's merges ends its task and not the issue (R12, R22): the merge
// of a's #42 makes a done while b still works, and the issue stands where its tasks put it, at b's
// implementation, not in verifying or done. Legion closes the open pull request of c, whose work a
// carries and which merges by nothing else, and leaves b's #45 open: b merges by itself.
//
// Its controls: takeMerge without its test of the other merges (otherMergesLeft), under which the
// issue enters verifying at a's merge; and closeOtherTaskPullRequests closing every other open task
// pull request, under which #45 is closed.
func TestAMergeBeforeTheLastEndsItsTaskAndNotTheIssue(t *testing.T) {
	t.Parallel()
	for _, withC := range []bool{false, true} {
		name := "a and b"
		if withC {
			name = "a, which needs c, and b"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, apply := twoMerging(t, withC)
			mustTake(t, "the merge of #42", apply("merged-42", ownMergedFact()))
			if got := taskStateIn(t, pool, "LEGION-208", "a"); got != record.TaskDone {
				t.Fatalf("task a stands %q after its merge, want done", got)
			}
			if got := taskStateIn(t, pool, "LEGION-208", "b"); got != record.TaskRunning {
				t.Fatalf("task b stands %q after a's merge, want running: a's merge moves no other task", got)
			}
			if got := storedIssue(t, pool, "LEGION-208"); got.Phase != phase.Implementing || got.Status == "done" || got.Status == "testing" {
				t.Fatalf("LEGION-208 stands in %s at %s after a's merge, want implementing, b's step: the merge ends a, not the issue", got.Phase, got.Status)
			}
			var want []record.TaskPullRequestsClose
			if withC {
				want = []record.TaskPullRequestsClose{{Generation: 1, Numbers: []int{46}, Comment: "Merged in #42."}}
			}
			if closes := pullRequestCloses(t, pool); (len(closes) != 0 || len(want) != 0) && !reflect.DeepEqual(closes, want) {
				t.Fatalf("the rows that close pull requests after a's merge = %+v, want %+v: b's #45 merges by itself", closes, want)
			}
		})
	}
}

// A task that needs a task that merges by itself starts once that merge is on main (R7, CHECK's
// statement (2), Attest.lean's needReady on infra-6532/several-merges): b, which needs a, waits
// while a, which says it merges, has only passed its steps, and starts once a is done at its merge.
// A task that attests that input starts once the input's last step passed (lastStepPassed): its
// steps passed, or it stands past them at its retro or its merge, or it waits for attestation at its
// last step's place, where a task that merges waits at its merge's gate. t runs `tester` alone and
// needs a, so it attests a. A need that merges by nothing of its own lets a task start once it
// passed its steps, as before.
//
// Its control: needsDone of the release before, under which b starts once a passed its steps and t
// never starts while a waits at its gate or stands at its retro or merge.
func TestATaskThatNeedsAnInputThatMergesByItselfStartsOnceThatMergeIsOnMain(t *testing.T) {
	t.Parallel()
	implementer := []record.PlanStep{{Role: "implementer", Type: "implementation", Position: 1}}
	tester := []record.PlanStep{{Role: "tester", Type: "testing", Position: 1}}
	planOf := func(a record.PlanTask) *record.StoredPlan {
		a.Task = "a"
		return &record.StoredPlan{TaskAttestations: true, Tasks: []record.PlanTask{
			a,
			{Task: "b", Needs: []string{"a"}, State: record.TaskWaiting},
			{Task: "t", Needs: []string{"a"}, State: record.TaskWaiting},
		}, Steps: map[string][]record.PlanStep{"a": implementer, "b": implementer, "t": tester}}
	}
	running := func(place record.TaskPlace, wait record.StepWait) record.PlanTask {
		return record.PlanTask{Merges: true, State: record.TaskRunning, Place: place, StepWait: wait}
	}
	lastStep := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	for _, tc := range []struct {
		name            string
		a               record.PlanTask
		bStarts, tStart bool
	}{
		{name: "a merges by itself and passed its steps", a: record.PlanTask{Merges: true, State: record.TaskPassed}, bStarts: false, tStart: true},
		{name: "a merges by itself and waits at its merge's gate", a: running(lastStep, record.StepWaitAttestation), bStarts: false, tStart: true},
		{name: "a merges by itself and stands at its retro", a: running(record.TaskPlace{Kind: record.PlaceRetro}, record.StepWaitNone), bStarts: false, tStart: true},
		{name: "a merges by itself and stands at its merge", a: running(record.TaskPlace{Kind: record.PlaceMerge}, record.StepWaitNone), bStarts: false, tStart: true},
		{name: "a merges by itself and is done at its merge", a: record.PlanTask{Merges: true, State: record.TaskDone}, bStarts: true, tStart: true},
		{name: "a merges by nothing of its own and passed its steps", a: record.PlanTask{State: record.TaskPassed}, bStarts: true, tStart: true},
		{name: "a merges by itself and still runs its last step", a: running(lastStep, record.StepWaitNone)},
		{name: "a merges by itself and waits for attestation at no step", a: running(record.TaskPlace{}, record.StepWaitAttestation)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stored := planOf(tc.a)
			b, _ := stored.TaskOf("b")
			tt, _ := stored.TaskOf("t")
			if got := needsDone(stored, stored.MergingSet(), b); got != tc.bStarts {
				t.Errorf("needsDone(b) = %t, want %t", got, tc.bStarts)
			}
			if got := needsDone(stored, stored.MergingSet(), tt); got != tc.tStart {
				t.Errorf("needsDone(t), which attests a, = %t, want %t", got, tc.tStart)
			}
		})
	}
}

// Each merge of a plan's tasks that merge by themselves has a production check of its own (R22):
// a and b each stand at their merge, a's own pull request #42 and b's #45. a's merge ends a and
// leaves the issue running, so it opens no check while b still works; b's merge, the last, moves the
// issue into verifying, and the read of its checks opens one check for each merge, each naming its
// pull request, its merge commit and its task.
//
// Its controls: mergesOfRun that admits no other task's merge, under which a's merge opens no
// check; and a check that names the issue's merging task (record.StoredPlan.MergingTask) whatever
// its merge, under which a's check names b.
func TestEachMergeOfTheTasksThatMergeHasItsOwnProductionCheck(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	clock := &checkClock{now: stepClock}
	engine.cfg.Clock, engine.cfg.ProductionCheckRole, engine.cfg.ProductionCheckBound = clock.Now, claim.RoleTester, checkBound
	root := stepRoot(t, pool, phase.Merging)
	atMerge := record.TaskPlace{Kind: record.PlaceMerge}
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskRunning, place: atMerge},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskRunning, place: atMerge})
	seedTaskBranch(t, pool, root.Key, "a", claim.IssueBranch(root.Key))
	bBranch := claim.IssueBranch(root.Key) + ".b"
	seedTaskBranch(t, pool, root.Key, "b", bBranch)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 45,
		Branch: bBranch, HeadSHA: "head-b", Failing: []string{}})
	apply := applyFacts(t, pool, engine)

	aMerged := ownMergedFact()
	aMerged.MergedAt = clock.now
	mustTake(t, "the merge of #42", apply("merged-42", aMerged))
	stillOpen(t, pool, root.Key, phase.Merging, "a's merge, with b at its merge")
	if check := productionCheck(t, pool, root.Key); check != nil {
		t.Fatalf("after a's merge, which leaves %s running, its check = %+v, want none while b works", root.Key, check)
	}
	clock.now = clock.now.Add(time.Minute)
	bMerged := intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 45, MergeSHA: "merge-45", HeadSHA: "head-b", MergedAt: clock.now}
	mustTake(t, "the merge of #45", apply("merged-45", bMerged))
	closedDone(t, pool, root.Key, "b's merge, the last")
	readTheChecks(t, pool, apply, root.Key)

	checks := checkOfEachMerge(t, pool, root.Key, "the read of the checks after both merges",
		record.Merge{Repo: "sjawhar/legion", Number: 42, SHA: "merge-42"}, record.Merge{Repo: "sjawhar/legion", Number: 45, SHA: "merge-45"})
	for at, task := range []string{"a", "b"} {
		if checks[at].Task != task || !checks[at].Open() {
			t.Fatalf("the check of the merge of task %s = %+v, want it open and naming task %s", task, checks[at], task)
		}
	}
}

// pullRequestBases is each row of the outbox that moves a task's pull request onto its base
// (record.TaskPullRequestBase), in the order it was queued.
func pullRequestBases(t *testing.T, pool *pgxpool.Pool) []record.TaskPullRequestBase {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select payload from outbox where kind = $1 order by id`, string(record.OutboxKindTaskPullRequestBase))
	var payloads [][]byte
	if err == nil {
		payloads, err = pgx.CollectRows(rows, pgx.RowTo[[]byte])
	}
	if err != nil {
		t.Fatalf("read the rows that move pull requests onto their base: %v", err)
	}
	bases := make([]record.TaskPullRequestBase, len(payloads))
	for i, payload := range payloads {
		if err := json.Unmarshal(payload, &bases[i]); err != nil {
			t.Fatalf("decode a row that moves a pull request onto its base: %v", err)
		}
	}
	return bases
}

// The merge of a task that merges by itself moves the open pull request of each task that needs it
// onto the base that task reads now (record.StoredPlan.BaseOf, R12): a says it merges and stands at
// its merge, its #42 on the issue's branch, and b needs a and implements, its #45 open on its own
// branch against a's, the issue's branch. a's merge queues one move of #45 onto main; c, which
// needs nothing, keeps its #46 on main and gets none.
//
// Its control: endTaskAtMerge with no move of the dependents' pull requests, under which none is
// queued and #45 stays against a branch whose work is on main.
func TestTheMergeOfANeedMovesItsDependentsPullRequestOntoItsBase(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Merging)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskRunning,
			place: record.TaskPlace{Kind: record.PlaceMerge}, merges: true},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, needs: []string{"a"}, state: record.TaskRunning,
			place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
		planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-3"}, state: record.TaskRunning,
			place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}})
	seedTaskBranch(t, pool, root.Key, "a", claim.IssueBranch(root.Key))
	for task, pr := range map[string]struct {
		number int
		base   string
	}{"b": {45, claim.IssueBranch(root.Key)}, "c": {46, "main"}} {
		branch := claim.IssueBranch(root.Key) + "." + task
		seedTaskBranch(t, pool, root.Key, task, branch)
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: pr.number,
			Branch: branch, Base: pr.base, HeadSHA: "head-" + task, Failing: []string{}})
	}
	apply := applyFacts(t, pool, noCheckEngine())
	mustTake(t, "the merge of #42", apply("merged-42", ownMergedFact()))
	if got := taskStateIn(t, pool, root.Key, "a"); got != record.TaskDone {
		t.Fatalf("task a stands %q after its merge, want done", got)
	}
	want := []record.TaskPullRequestBase{{Generation: root.Generation, Task: "b", Number: 45, Base: "main"}}
	if got := pullRequestBases(t, pool); !reflect.DeepEqual(got, want) {
		t.Fatalf("the rows that move pull requests onto their base after a's merge = %+v, want %+v", got, want)
	}
}
