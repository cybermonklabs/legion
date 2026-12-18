package workflow

// The work of each task of a plan of several stands on its own when the steps that run are of
// different roles, so every fact of a role reaches the step of one task: a stop or a failed claim
// holds its own task alone, a task starts once its needs are done, a version adds, changes, removes
// and starts tasks again by the state of each, a parent's wait holds the start of the one task its
// children hold, each task keeps its own counts, and a retry is told its own task's new text.

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// startsOfTask is each start of role in key's outbox of plan task task, oldest first.
func startsOfTask(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role, task string) []record.SuperviseRequest {
	t.Helper()
	return slices.DeleteFunc(roleStartsOf(t, pool, key, role), func(start record.SuperviseRequest) bool { return start.PlanTask != task })
}

// seedRolesAToE writes the plan a to e of one step each, of three roles: a, `implementer:a`, and
// b, `tester:b`, need nothing; c, `reviewer:c`, needs b; d, `tester:d`, needs a and c; and e,
// `implementer:e`, needs d, so e is the task that merges.
func seedRolesAToE(t *testing.T, pool *pgxpool.Pool, root record.Issue) {
	t.Helper()
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"implementer"}, state: record.TaskWaiting},
		planTask{id: "b", steps: []string{"tester:b"}, agents: []claim.Agent{"tester"}, state: record.TaskWaiting},
		planTask{id: "c", steps: []string{"reviewer:c"}, agents: []claim.Agent{"reviewer"}, needs: []string{"b"}, state: record.TaskWaiting},
		planTask{id: "d", steps: []string{"tester:d"}, agents: []claim.Agent{"tester"}, needs: []string{"a", "c"}, state: record.TaskWaiting},
		planTask{id: "e", steps: []string{"implementer:e"}, agents: []claim.Agent{"implementer"}, needs: []string{"d"}, state: record.TaskWaiting})
}

// Each task starts once the tasks it needs are done, whatever the roles of their steps, in the
// transaction that does the last of them, and the tasks that need nothing start with the first
// step: of the plan seedRolesAToE writes, at the first step a's implementer and b's tester start
// and c, d and e wait. b passes: c's reviewer starts and d waits. a passes: d still waits, for c.
// c passes: d's tester starts. d passes: e's implementer starts, and the issue stands in
// implementing. e passes: its merge, with its retro beside it, since e merges and the run, of this
// release, walks the retro beside the merge.
//
// The fault it catches is a task that starts before its needs are done (its control: needsDone
// answering true for every task, so c starts at the first step beside a and b, and the assertion
// that c waits fails).
func TestTasksOfTwoRolesEachStartWhenTheirNeedsAreDone(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedRolesAToE(t, pool, root)
	noAct := record.TaskPlace{}

	firstStep(t, pool, engine, root.Key)

	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskRunning, stepPlace(1))
	assertTask(t, tasks, "b", record.TaskRunning, stepPlace(1))
	assertTask(t, tasks, "c", record.TaskWaiting, noAct)
	assertTask(t, tasks, "d", record.TaskWaiting, noAct)
	assertTask(t, tasks, "e", record.TaskWaiting, noAct)
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Implementing || issue.Hold != nil {
		t.Fatalf("%s at its first step stands in %s (hold %+v), want implementing, where a runs", root.Key, issue.Phase, issue.Hold)
	}
	if a, b := startsOfTask(t, pool, root.Key, claim.RoleImplementer, "a"), startsOfTask(t, pool, root.Key, claim.RoleTester, "b"); len(a) != 1 || len(b) != 1 {
		t.Fatalf("the starts of %s at its first step are a's implementer's %+v and b's tester's %+v, want one of each", root.Key, a, b)
	}

	taskMoves(t, pool, engine, root.Key, "b", TriggerTesterPassed, "")
	tasks = tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "b", record.TaskDone, stepPlace(1))
	assertTask(t, tasks, "c", record.TaskRunning, stepPlace(1))
	assertTask(t, tasks, "d", record.TaskWaiting, noAct)
	if starts := startsOfTask(t, pool, root.Key, claim.RoleReviewer, "c"); len(starts) != 1 {
		t.Fatalf("the reviewer's starts of c = %+v, want one", starts)
	}

	taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")
	tasks = tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskDone, stepPlace(1))
	assertTask(t, tasks, "d", record.TaskWaiting, noAct)

	taskMoves(t, pool, engine, root.Key, "c", TriggerReviewApproved, "")
	tasks = tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "c", record.TaskDone, stepPlace(1))
	assertTask(t, tasks, "d", record.TaskRunning, stepPlace(1))
	assertTask(t, tasks, "e", record.TaskWaiting, noAct)

	taskMoves(t, pool, engine, root.Key, "d", TriggerTesterPassed, "")
	tasks = tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "d", record.TaskDone, stepPlace(1))
	assertTask(t, tasks, "e", record.TaskRunning, stepPlace(1))
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Implementing {
		t.Fatalf("%s while e implements stands in %s, want implementing", root.Key, issue.Phase)
	}

	// e passes on its own pull request on its own branch: the implementer's pass moves a task only
	// on an open or merged pull request of its own (hasOpenOrMergedPR).
	seedTaskPRs(t, pool, root.Key, "e")
	taskMoves(t, pool, engine, root.Key, "e", TriggerImplementationReady, "")
	tasks = tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "e", record.TaskRunning, record.TaskPlace{Kind: record.PlaceMerge})
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Merging || issue.Hold != nil {
		t.Fatalf("%s after e passed stands in %s (hold %+v), want merging, with the retro beside it: e is the task that merges", root.Key, issue.Phase, issue.Hold)
	}
}

// planReadCount is a store that counts its reads of a plan (record.Store.Plan).
type planReadCount struct {
	record.Store
	reads int
}

func (s *planReadCount) Plan(ctx context.Context, tx pgx.Tx, issue string, generation uint64) (*record.StoredPlan, error) {
	s.reads++
	return s.Store.Plan(ctx, tx, issue, generation)
}

// A ready start reads the plan twice: where the start gives the task its branch (startTaskCopy,
// after record.Store.AssignTaskBranch) and where it writes the issue where its tasks put it
// (putScope, over the plan read after the task's move). Its scope, its start and the next task's
// scope read the plan the caller read, as those two reads left it (TaskScope.plan). The one task of
// a plan of one, waiting at admitted, starts at its first step.
//
// The fault it catches is a start that reads the plan again for each part of it (its control: the
// ready start reading the task's scope from the store, Engine.scopeOf, in place of the plan the
// caller read, which counts three).
func TestAReadyStartOfAPlanOfOneTaskReadsThePlanTwice(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	counting := &planReadCount{Store: engine.store}
	engine.store = counting
	root := stepRoot(t, pool, phase.Admitted)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"implementer"}, state: record.TaskWaiting})

	reads := -1
	onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		stored, err := engine.store.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return err
		}
		counting.reads = 0
		if err := engine.startReady(ctx, tx, issue, stored, "", "the owner gave version 1 of the plan"); err != nil {
			return err
		}
		reads = counting.reads
		return nil
	})

	if reads != 2 {
		t.Fatalf("the ready start of task a read the plan %d times, want 2", reads)
	}
	assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskRunning, stepPlace(1))
	if starts := startsOfTask(t, pool, root.Key, claim.RoleImplementer, "a"); len(starts) != 1 {
		t.Fatalf("the implementer's starts of a = %+v, want one", starts)
	}
}

// A later version adds, changes and removes tasks by the state of each, whatever the roles of
// their steps. Of tasks a (`implementer:a reviewer:ar`, running at its implementer's step), g
// (`tester:g`, needing a), k (`tester:k`, needing a) and z (`implementer:z`, needing g and k, the
// task that merges), version 2 adds f (`implementer:f`, needing g, which z now needs in place of g
// and k), changes g's steps to `tester:g reviewer:gr` and removes k, none of which has started:
// Legion takes it, f and g wait, g with its two steps, and k is gone, never started. Version 3
// gives the running a's step 1 a role of another phase (a tester's in place of its implementer's)
// and is refused with the one reason that names a, and a keeps
// the steps it started with: its review approved, a is done at step 2, its last. g, whose need is
// done, starts and runs its changed steps, its tester's pass moving it to its new review; no tester
// of k ever starts.
//
// The fault it catches is a version that changes what runs (its control: plan.RunningChange taking
// a change of the running step's phase, under which version 3 is taken and the assertion of the
// refusal fails), and a version 3 that register_plan refuses before the engine reads it, so the
// engine judges a plan no owner can give (its control: the version 3 `tester:at reviewer:ar`,
// whose tester has no work to judge, under which plan.Refusals answers a reason).
func TestAVersionAddsChangesAndRemovesTasksOfTwoRoles(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer:a", "reviewer:ar"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "g", steps: []string{"tester:g"}, agents: []claim.Agent{"tester"}, needs: []string{"a"}, state: record.TaskWaiting},
		planTask{id: "k", steps: []string{"tester:k"}, agents: []claim.Agent{"tester"}, needs: []string{"a"}, state: record.TaskWaiting},
		planTask{id: "z", steps: []string{"implementer:z"}, agents: []claim.Agent{"implementer"}, needs: []string{"g", "k"}, state: record.TaskWaiting})
	apply := applyFacts(t, pool, engine)
	aBlock := keyed(t, "a", "", []string{"implementer:a", "reviewer:ar"})
	fBlock := keyed(t, "f", "", []string{"implementer:f"}, "g")
	gChanged := keyed(t, "g", "", []string{"tester:g", "reviewer:gr"}, "a")
	zBlock := keyed(t, "z", "", []string{"implementer:z"}, "f")

	mustTake(t, "version 2", apply("version-2", laterVersion(t, root.Key, root.Generation, 2, aBlock, fBlock, gChanged, zBlock)))

	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskRunning, stepPlace(1))
	assertTask(t, tasks, "f", record.TaskWaiting, record.TaskPlace{})
	assertTask(t, tasks, "g", record.TaskWaiting, record.TaskPlace{})
	assertTask(t, tasks, "z", record.TaskWaiting, record.TaskPlace{})
	if _, ok := tasks["k"]; ok {
		t.Fatalf("the plan of %s holds k after version 2 removed it", root.Key)
	}
	if got := stepWords(t, pool, engine, root.Key, "g"); !slices.Equal(got, []string{"tester:g", "reviewer:gr"}) {
		t.Fatalf("task g's steps after version 2 = %v, want tester:g reviewer:gr", got)
	}

	third := laterVersion(t, root.Key, root.Generation, 3,
		keyed(t, "a", "", []string{"tester:at", "implementer:a", "reviewer:ar"}), fBlock, gChanged, zBlock)
	// The route holds each version to plan.Refusals before the engine reads it (api's plan route).
	if refused := plan.Refusals(third.Plan, engine.cfg.Deployment); len(refused) != 0 {
		t.Fatalf("version 3 is a plan register_plan refuses before the engine reads it: %+v", refused)
	}
	result := apply("version-3", third)

	if want := intake.PlanRefused([]plan.Refusal{plan.RunningTaskChanged("a")}); !reflect.DeepEqual(result.Refusal, want) {
		t.Fatalf("version 3, which gives the running a's step 1 a role of another phase, = %+v, want refused with the one reason of a, %+v", result.Refusal, want)
	}
	if got := stepWords(t, pool, engine, root.Key, "a"); !slices.Equal(got, []string{"implementer:a", "reviewer:ar"}) {
		t.Fatalf("task a's steps after version 3 was refused = %v, want the steps it started with", got)
	}

	taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")
	taskMoves(t, pool, engine, root.Key, "a", TriggerReviewApproved, "")
	tasks = tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskDone, stepPlace(2))
	assertTask(t, tasks, "g", record.TaskRunning, stepPlace(1))
	taskMoves(t, pool, engine, root.Key, "g", TriggerTesterPassed, "")

	tasks = tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "g", record.TaskRunning, stepPlace(2))
	if a, g := startsOfTask(t, pool, root.Key, claim.RoleReviewer, "a"), startsOfTask(t, pool, root.Key, claim.RoleReviewer, "g"); len(a) != 1 || len(g) != 1 {
		t.Fatalf("the reviewer's starts of %s are a's %+v and g's %+v, want a's review, then g's on its changed steps", root.Key, a, g)
	}
	if starts := startsOfTask(t, pool, root.Key, claim.RoleTester, "k"); len(starts) != 0 {
		t.Fatalf("the tester's starts of k = %+v, want none: k never started", starts)
	}
}

// A failed claim holds the task of its role's step and no other, while a task of another role
// goes on: tasks a, `implementer reviewer`, and b, `planner implementer:b`, run at their first
// steps, and c, which needs both, waits (twoRunning). The implementer's claim fails: a is held at
// its step for the failed claim, b runs on, the issue stands in planning with no hold, and the
// owner's held notice names the task and the step, `task a, step 1`. The owner's escalation holds
// a for that reason and names a again, and a retry that names no claim releases it. With the
// planner's claim and the implementer's both failed, a and b are both held and the issue stands
// held; a retry that names no task is refused TASK_REQUIRED, naming a and b, and changes nothing,
// and retries naming a and then b release each held task and start each one's role again, told the
// retry's reason.
//
// The fault it catches is a failed claim that holds every task of the issue (its control: a held or
// stopped task holds the issue whatever task runs, under which the issue stands held while b runs).
func TestAFailedClaimOfOneRoleHoldsItsTaskAndTheTaskOfAnotherGoesOn(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	twoRunning(t, pool, engine, root)
	apply := applyFacts(t, pool, engine)

	mustTake(t, "the failure of a's implementer", apply("implementer-failed", failedClaim(root.Key, claim.RoleImplementer)))

	tasks := tasksOf(t, pool, engine, root.Key)
	assertHeld(t, tasks, "a", stepPlace(1), "")
	assertRuns(t, tasks, "b", stepPlace(1))
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Planning || issue.Hold != nil {
		t.Fatalf("%s after a's implementer failed stands in %s (hold %+v), want planning with no hold: b runs on", root.Key, issue.Phase, issue.Hold)
	}
	held := noticesOfKind(t, pool, root.Key, "held")
	if len(held) != 1 || held[0].Role != claim.RoleImplementer || held[0].Phase != phase.Implementing || held[0].Summary != "task a, step 1" || held[0].Reason != "" {
		t.Fatalf("the held notices of %s = %+v, want one of the implementer's hold from implementing naming task a, step 1, with no reason", root.Key, held)
	}

	mustTake(t, "the escalation of the one held task", apply("escalate", intake.RetryOrEscalate{Issue: root.Key, Decision: intake.EscalateDecision, Reason: "a keeps failing"}))
	assertHeld(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(1), record.HoldEscalated)
	held = noticesOfKind(t, pool, root.Key, "held")
	if last := held[len(held)-1]; last.Reason != string(record.HoldEscalated) || last.Escalation != "a keeps failing" || last.Summary != "task a, step 1" {
		t.Fatalf("the newest held notice of %s = %+v, want the escalation of task a, step 1, for %q", root.Key, last, "a keeps failing")
	}
	mustTake(t, "the retry of the one held task", apply("retry-the-held", intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision}))
	tasks = tasksOf(t, pool, engine, root.Key)
	assertRuns(t, tasks, "a", stepPlace(1))
	assertRuns(t, tasks, "b", stepPlace(1))

	mustTake(t, "the failure of b's planner", apply("planner-failed", failedClaim(root.Key, claim.RolePlanner)))
	mustTake(t, "the second failure of a's implementer", apply("implementer-failed-again", failedClaim(root.Key, claim.RoleImplementer)))
	tasks = tasksOf(t, pool, engine, root.Key)
	assertHeld(t, tasks, "a", stepPlace(1), "")
	assertHeld(t, tasks, "b", stepPlace(1), "")
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Held || issue.Hold == nil {
		t.Fatalf("%s with a and b held stands in %s (hold %+v), want held: no task runs", root.Key, issue.Phase, issue.Hold)
	}

	// With both a and b held, a retry that names no task is refused, changing nothing; then naming a
	// and b releases each one and starts its own role.
	const lastRetry = "try both again"
	mustRefuse(t, "a retry that names no task", apply("retry-none", intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision, Reason: lastRetry}),
		"TASK_REQUIRED", "tasks a, b of LEGION-208 each stand at held: name the task with task.")
	tasks = tasksOf(t, pool, engine, root.Key)
	assertHeld(t, tasks, "a", stepPlace(1), "")
	assertHeld(t, tasks, "b", stepPlace(1), "")

	mustTake(t, "the retry of a", apply("retry-a", intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision, Reason: lastRetry, Task: "a"}))
	tasks = tasksOf(t, pool, engine, root.Key)
	assertRuns(t, tasks, "a", stepPlace(1))
	assertHeld(t, tasks, "b", stepPlace(1), "")
	mustTake(t, "the retry of b", apply("retry-b", intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision, Reason: lastRetry, Task: "b"}))
	tasks = tasksOf(t, pool, engine, root.Key)
	assertRuns(t, tasks, "a", stepPlace(1))
	assertRuns(t, tasks, "b", stepPlace(1))
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Planning || issue.Hold != nil {
		t.Fatalf("%s after the retry of each held task stands in %s (hold %+v), want planning with no hold", root.Key, issue.Phase, issue.Hold)
	}
	told := func(role claim.Role, task string) bool {
		return slices.ContainsFunc(startsOfTask(t, pool, root.Key, role, task), func(start record.SuperviseRequest) bool {
			return strings.Contains(start.Task, lastRetry)
		})
	}
	if !told(claim.RoleImplementer, "a") || !told(claim.RolePlanner, "b") {
		t.Fatalf("the starts of %s after the last retry tell a's implementer %t and b's planner %t of it, want both",
			root.Key, told(claim.RoleImplementer, "a"), told(claim.RolePlanner, "b"))
	}
}

// childrenTasks seeds the owner migration's state: b's review start is held, a implements,
// and c waits for both. No register_plan can add those tasks after b's wait begins.
func childrenTasks(t *testing.T, pool *pgxpool.Pool) record.Issue {
	t.Helper()
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"tester", "reviewer"}, agents: []claim.Agent{"tester", "reviewer-2"}, state: record.TaskRunning, place: stepPlace(2)},
		planTask{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"c"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	mirrorChild(t, pool, cwChild, root.Key, "todo", 1)
	cwOwnedWait(t, pool, root.Key, "b", phase.Reviewing, phase.Implementing, "in_progress")
	return storedIssue(t, pool, root.Key)
}

// This starts from the state the owner migration leaves: b owns its held review start, a
// implements freely, and c needs both. No register_plan reaches this running multi-task state.
// The issue stands in implementing, with b's wait beside a's work. Once the child is done,
// the return starts b's reviewer alone and clears the wait.
func TestAParentOfTwoTasksOfTwoRolesWaitsHoldingTheStartOfOne(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := childrenTasks(t, pool)

	waiting := issueOf(t, pool, engine, root.Key)
	if waiting.Phase != phase.Implementing || !sameOwnedWait(waiting.ChildrenWait, root.ChildrenWait) ||
		waiting.ChildrenWait.Owner.String() != "b" || waiting.ChildrenWait.Start != phase.Reviewing {
		t.Fatalf("%s stands in %s holding %+v, want a's implementing phase beside b's owned review wait", root.Key, waiting.Phase, waiting.ChildrenWait)
	}
	tasks := tasksOf(t, pool, engine, root.Key)
	assertRuns(t, tasks, "a", stepPlace(1))
	assertRuns(t, tasks, "b", stepPlace(2))
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleReviewer); len(starts) != 0 {
		t.Fatalf("the reviewer's starts during the wait = %+v, want none", starts)
	}

	returnsFromChildren(t, pool, engine, root.Key)

	if back := issueOf(t, pool, engine, root.Key); back.Phase != phase.Implementing || back.ChildrenWait != nil {
		t.Fatalf("%s after the return stands in %s holding %+v, want implementing, where its tasks stand, holding nothing", root.Key, back.Phase, back.ChildrenWait)
	}
	tasks = tasksOf(t, pool, engine, root.Key)
	assertRuns(t, tasks, "a", stepPlace(1))
	assertRuns(t, tasks, "b", stepPlace(2))
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleReviewer); len(starts) != 1 || starts[0].PlanTask != "b" || starts[0].Phase != phase.Reviewing {
		t.Fatalf("the reviewer's starts after the return = %+v, want one of reviewing, of b", starts)
	}
}

// This starts from the state the owner migration leaves; no register_plan reaches it. b owns
// its held review start while a's implementer works freely and c waits for both. The return
// starts b's reviewer alone: a's implementer is given no extra start, and the issue stands in
// implementing with no wait.
//
// The fault it catches is a return that guesses the held starts from where each running task
// stands (its control: the return starts every running task at its place, under which a's
// implementer, already at work, is started again).
func TestTheReturnFromChildrenStartsNoTaskOfAnotherRoleThatHoldsNoStart(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := childrenTasks(t, pool)

	if waiting := issueOf(t, pool, engine, root.Key); waiting.Phase != phase.Implementing ||
		!sameOwnedWait(waiting.ChildrenWait, root.ChildrenWait) || waiting.ChildrenWait.Owner.String() != "b" ||
		waiting.ChildrenWait.Start != phase.Reviewing {
		t.Fatalf("%s stands in %s holding %+v, want a's implementing phase beside b's owned review wait", root.Key, waiting.Phase, waiting.ChildrenWait)
	}
	before := len(startsOfTask(t, pool, root.Key, claim.RoleImplementer, "a"))

	returnsFromChildren(t, pool, engine, root.Key)

	if after := len(startsOfTask(t, pool, root.Key, claim.RoleImplementer, "a")); after != before {
		t.Fatalf("the starts of a's implementer after the return = %d, want the %d it had: a held no start, and its implementer works on", after, before)
	}
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleReviewer); len(starts) != 1 || starts[0].PlanTask != "b" {
		t.Fatalf("the reviewer's starts after the return = %+v, want one, b's", starts)
	}
	tasks := tasksOf(t, pool, engine, root.Key)
	assertRuns(t, tasks, "a", stepPlace(1))
	assertRuns(t, tasks, "b", stepPlace(2))
	if back := issueOf(t, pool, engine, root.Key); back.Phase != phase.Implementing || back.ChildrenWait != nil {
		t.Fatalf("%s after the return stands in %s holding %+v, want implementing, where its tasks put it, holding nothing", root.Key, back.Phase, back.ChildrenWait)
	}
}

// Two tasks of one issue keep their own counts of returns, whatever the roles of their steps: of
// tasks a, `implementer reviewer`, at its review, and b, `implementer tester`, at its test, b's
// test fails once and a's review requests changes three times. b's implementer is the role's
// second agent, implementer-2, whose step is of its own role, so it starts on a claim of its own
// and a's implementer does not wait for it. a counts 3 rounds and 3 passes, b 1 pass; the owner is
// told review_round_cap once, in a notice that names task a. With the hook a deployment runs that
// names none (config.DefaultHooks: implementer, tester and reviewer), a's fifth return prompts the
// implementer and the reviewer, each prompt naming task a, and no tester: a has no tester step.
//
// The fault it catches is counts that one task shares with another (its control: the counts read
// and written for the plan's first task whatever the task, which raises a's passes to 4 with b's
// one return), and a hook that prompts a role a has no step of (its control: taskWorks answering
// true for every role, under which the tester is prompted too).
func TestTwoTasksOfTwoRolesKeepTheirOwnCounts(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Testing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)},
		planTask{id: "b", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer-2", "tester"}, state: record.TaskRunning, place: stepPlace(2)},
		planTask{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"c"}, needs: []string{"a", "b"}, state: record.TaskWaiting})

	taskMoves(t, pool, engine, root.Key, "b", TriggerTesterFailed, "the widget breaks")
	taskMoves(t, pool, engine, root.Key, "a", TriggerReviewRejected, changesBody)
	for range 2 {
		taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")
		taskMoves(t, pool, engine, root.Key, "a", TriggerReviewRejected, changesBody)
	}

	tasks := tasksOf(t, pool, engine, root.Key)
	if a := tasks["a"].Counts; a.Rounds != 3 || a.Pass != 3 {
		t.Fatalf("task a counts %d rounds and %d passes, want 3 and 3: its own three returns", a.Rounds, a.Pass)
	}
	if b := tasks["b"].Counts; b.Pass != 1 {
		t.Fatalf("task b counts %d passes, want 1: its own one return", b.Pass)
	}
	// The cap's one notice names task a before its counts (taskLabel).
	opens := "task a: " + capCounts(3, 3, 0)
	if notices := noticesOf(t, pool, root.Key, "pr-blocked"); len(notices) != 1 || !strings.HasPrefix(notices[0].Reason, opens) {
		t.Fatalf("the pr-blocked notices of %s = %+v, want the one of review_round_cap, opening with %q", root.Key, notices, opens)
	}

	for range 2 {
		taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")
		taskMoves(t, pool, engine, root.Key, "a", TriggerReviewRejected, changesBody)
	}

	prompted := map[claim.Role]int{}
	for _, prompt := range hookPrompts(t, pool) {
		if !strings.HasPrefix(prompt.Prompt, "task a: ") {
			t.Fatalf("the hook prompt %+v names no task a: want each prompt of a's fifth return to name task a", prompt)
		}
		prompted[prompt.Role]++
	}
	if want := map[claim.Role]int{claim.RoleImplementer: 1, claim.RoleReviewer: 1}; !reflect.DeepEqual(prompted, want) {
		t.Fatalf("the hook prompted %v at a's fifth return, want a's implementer and a's reviewer once each: %v", prompted, want)
	}
}

// A work-back hook on a plan of several tasks prompts a role the deployment defines where the task
// whose return fired it has a step of that role: of tasks a, `implementer checker`, at the
// checker's step, and b, `implementer tester`, at its test, with c needing both, the checker's fail
// of a fires a hook on every move back that names the implementer, the checker and the tester. The
// hook prompts a's implementer and a's checker, each prompt naming task a, and no tester: a has no
// tester step.
//
// The fault it catches is a hook that reads the role of a step on the phase the step runs as, which
// for a role the deployment defines is step and names no role, so the checker is never prompted
// (its control: taskWorks reading phase.RoleFor over the line, under which the implementer alone is
// prompted).
func TestAHookOnATaskOfSeveralPromptsTheDeploymentRoleOfItsStep(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := withDeployment(stepEngine(nil))
	engine.cfg.Hooks = []Hook{{Name: "nudge", On: HookEventWorkBack, Every: 1,
		Roles: []claim.Role{claim.RoleImplementer, "checker", claim.RoleTester}, Prompt: "Look again."}}
	root := stepRoot(t, pool, phase.Step)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "checker"}, agents: []claim.Agent{"implementer", "checker"}, state: record.TaskRunning, place: stepPlace(2)},
		planTask{id: "b", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer-2", "tester"}, state: record.TaskRunning, place: stepPlace(2)},
		planTask{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"implementer-3"}, needs: []string{"a", "b"}, state: record.TaskWaiting})

	taskMoves(t, pool, engine, root.Key, "a", TriggerStepFailed, "")

	prompts := hookPrompts(t, pool)
	for _, prompt := range prompts {
		if !strings.HasPrefix(prompt.Prompt, "task a: ") {
			t.Fatalf("the hook prompt %+v names no task a: want each prompt of a's return to name task a", prompt)
		}
	}
	if want := []string{"implementer", "checker"}; !sameStrings(promptRoles(prompts), want) {
		t.Fatalf("the hook prompted %v at the fail of a's checker, want %v: a's implementer and a's checker, in the hook's order, and no tester",
			promptRoles(prompts), want)
	}
}

// The new text of one of two running tasks reaches the retry of the failed claim of that task's
// role: while a and b run at steps of different roles (twoRunning), a version changes only a's
// text; the claim of the implementer, a's role, then fails, which holds a at its step and leaves b
// running, and the operator's retry releases a and starts its implementer again, told the new text
// and not the old.
//
// The fault it catches is a later start that reads the text of the version its task started with
// (its control: the version keeping the stored text of a running task whose text alone it changes,
// under which the retry is told "Do a.").
func TestTheNewTextOfOneOfTwoTasksReachesTheRetryOfItsRolesFailedClaim(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	twoRunning(t, pool, engine, root)
	retextA(t, pool, engine, root, 2)
	apply := applyFacts(t, pool, engine)
	mustTake(t, "the failure of a's implementer", apply("implementer-failed", failedClaim(root.Key, claim.RoleImplementer)))
	tasks := tasksOf(t, pool, engine, root.Key)
	assertHeld(t, tasks, "a", stepPlace(1), "")
	assertRuns(t, tasks, "b", stepPlace(1))

	mustTake(t, "the operator's retry of a's implementer", apply("retry-implementer",
		intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision, Reason: "try a again"}))

	assertRuns(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(1))
	starts := startsIn(t, pool, root.Key, claim.RoleImplementer, phase.Implementing)
	at := slices.IndexFunc(starts, func(start record.SuperviseRequest) bool { return start.ResendEntry })
	if at < 0 {
		t.Fatalf("the implementer's starts of %s in implementing = %+v, want the retry's", root.Key, starts)
	}
	holdsText(t, "retried implementer of a", starts[at].Task, aNow, aWas)
}
