package workflow

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// joinWaits writes that the step of task of the plan of key at generation, running at its place,
// waits for the end of its join since the engine's clock, as the start of a task writes it
// (record.Store.WaitForJoin), and answers the attempt of that join.
func joinWaits(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, task string) int {
	t.Helper()
	var attempt int
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		attempt, err = record.NewStore().WaitForJoin(t.Context(), tx, key, generation, task, stepClock)
		return err
	})
	return attempt
}

// joinedFact is the end of the join of task d of key at generation onto d's branch from its need
// c, in which GitHub refused c as a conflict and refused the merge of d's join branch into d's
// branch.
func joinedFact(key string, generation uint64) intake.TaskJoined {
	return intake.TaskJoined{Issue: key, Generation: generation, Task: "d", Branch: "legion/" + key + ".d", Needs: []string{"c"},
		Conflicts: []string{"c"}, Unmerged: true, Attempt: 1}
}

// countedStarts is the count of starts of the step of task of key at place, and its run, as the
// store holds them, which fails the test where the step counts none.
func countedStarts(t *testing.T, pool *pgxpool.Pool, key, task string, place record.TaskPlace) string {
	t.Helper()
	starts, err := startRows(t.Context(), pool)
	if err != nil {
		t.Fatalf("read the counts of starts: %v", err)
	}
	count, ok := starts[fmt.Sprintf("%s %s %s %d", key, task, place.Kind, place.Position)]
	if !ok {
		t.Fatalf("the step of task %s at %+v counts no start, want its start counted", task, place)
	}
	return count
}

// joinFactSpent fails the test unless result is a fact the engine spent with no refusal.
func joinFactSpent(t *testing.T, what string, result intake.Result) {
	t.Helper()
	if result.Refusal != nil || result.Unspent {
		t.Fatalf("%s = %+v (refusal %+v), want it spent with no refusal", what, result, result.Refusal)
	}
}

// The end of a join is a fact that starts the step that waits for it: task d, `implementer`, needs
// c, which is done, and runs at its first step, which waits for its join. The end of the join of c
// into d's branch, which GitHub refused as a conflict, writes c as d's join conflict and that its
// join branch did not merge, ends d's wait and starts d's step in the same transaction: its start
// is counted and queued once, for d's agent. A fact of an earlier generation, and one of a join
// onto another branch or from other needs (a row a stop and a later version of d left behind, which
// the start again replaced with a row of its own), change nothing; so do the same fact again and
// the end of another row of the same join, since d's step waits for nothing then.
//
// The fault it catches is a join that ends and starts nothing, so its task waits for ever (its
// control: the handler without its start: no start is queued, and the test fails).
func TestTheEndOfAJoinStartsTheStepThatWaits(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _ := waitEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, needs: []string{"c"}, state: record.TaskRunning, place: stepPlace(1)})
	seedTaskBranch(t, pool, root.Key, "d", "legion/"+root.Key+".d")
	joinWaits(t, pool, root.Key, root.Generation, "d")
	apply := applyFactsRaw(t, pool, engine)
	unchanged := func(what string) {
		t.Helper()
		tasks := tasksOf(t, pool, engine, root.Key)
		assertWaits(t, tasks, "d", stepPlace(1), record.StepWaitJoin)
		if conflicts := tasks["d"].JoinConflicts; len(conflicts) != 0 || tasks["d"].JoinUnmerged {
			t.Fatalf("after %s task d holds the join conflicts %v (unmerged %t), want none", what, conflicts, tasks["d"].JoinUnmerged)
		}
		if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 0 {
			t.Fatalf("after %s the implementer's starts of %s = %+v, want none: d's step waits for its join", what, root.Key, starts)
		}
		assertNothingStarted(t, pool, root.Key, "d", stepPlace(1))
	}

	joinFactSpent(t, "the end of a join of an earlier generation", apply("task-joined:earlier", joinedFact(root.Key, root.Generation-1)))
	unchanged("the end of a join of an earlier generation")
	otherBranch := joinedFact(root.Key, root.Generation)
	otherBranch.Branch = "legion/" + root.Key
	joinFactSpent(t, "the end of a join onto another branch", apply("task-joined:other-branch", otherBranch))
	unchanged("the end of a join onto another branch")
	otherNeeds := joinedFact(root.Key, root.Generation)
	otherNeeds.Needs = []string{"b", "c"}
	joinFactSpent(t, "the end of a join from other needs", apply("task-joined:other-needs", otherNeeds))
	unchanged("the end of a join from other needs")

	joinFactSpent(t, "the end of d's join", apply("task-joined:1", joinedFact(root.Key, root.Generation)))

	tasks := tasksOf(t, pool, engine, root.Key)
	assertWaits(t, tasks, "d", stepPlace(1), record.StepWaitNone)
	if conflicts := tasks["d"].JoinConflicts; !slices.Equal(conflicts, []string{"c"}) || !tasks["d"].JoinUnmerged {
		t.Fatalf("task d's join conflicts = %v (unmerged %t), want [c] and unmerged", conflicts, tasks["d"].JoinUnmerged)
	}
	starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer)
	if len(starts) != 1 {
		t.Fatalf("the implementer's starts of %s = %+v, want d's one", root.Key, starts)
	}
	assertStartOf(t, starts[0], "d")
	counted := countedStarts(t, pool, root.Key, "d", stepPlace(1))

	for _, id := range []string{"task-joined:1", "task-joined:2"} {
		apply(id, joinedFact(root.Key, root.Generation))
		if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 1 {
			t.Fatalf("after the end of d's join applied again as %s the implementer's starts = %+v, want d's one", id, starts)
		}
		if again := countedStarts(t, pool, root.Key, "d", stepPlace(1)); again != counted {
			t.Fatalf("after the end of d's join applied again as %s d's step counts the starts %q, want %q", id, again, counted)
		}
	}
}

// Where the agent of the step whose join ends runs a step of another task, the step waits for its
// agent instead: task m runs its step of agent k, and d's step, of agent k too, waits for its join.
// The end of d's join writes its conflicts and moves its wait to its agent: no start of d's step is
// counted or queued. Task z, needing d and m and not started, is the plan's one task that no task
// needs, as intake requires (record.HoldPlanSinks).
func TestTheEndOfAJoinWhoseAgentIsBusyWaitsForTheAgent(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _ := waitEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedKeyed(t, pool, root.Key, root.Generation,
		keyedTask{id: "c", steps: []string{"reviewer"}, state: record.TaskDone, place: stepPlace(1)},
		keyedTask{id: "d", steps: []string{"tester:k"}, needs: []string{"c"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "m", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "z", steps: []string{"reviewer"}, needs: []string{"d", "m"}, state: record.TaskWaiting})
	seedTaskBranch(t, pool, root.Key, "d", "legion/"+root.Key+".d")
	joinWaits(t, pool, root.Key, root.Generation, "d")

	joinFactSpent(t, "the end of d's join", applyFactsRaw(t, pool, engine)("task-joined:1", joinedFact(root.Key, root.Generation)))

	tasks := tasksOf(t, pool, engine, root.Key)
	assertWaits(t, tasks, "d", stepPlace(1), record.StepWaitAgent)
	if conflicts := tasks["d"].JoinConflicts; !slices.Equal(conflicts, []string{"c"}) {
		t.Fatalf("task d's join conflicts = %v, want [c]", conflicts)
	}
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleTester); len(starts) != 0 {
		t.Fatalf("the tester's starts of %s = %+v, want none: k runs m's step", root.Key, starts)
	}
	assertNothingStarted(t, pool, root.Key, "d", stepPlace(1))
}

// ownerAndAddedTask seeds the root whose task a, `implementer:a reviewer`, the owner of its wait
// on its open child, holds its start of reviewing at its step 2, the wait a released parent of one
// task held (cwOwnedWait), with z, which needs a, waiting; and gives version 2 of its plan, which
// adds f, `implementer:f`, needing nothing, z needing a and f, through apply, which ends no join by
// itself. f's first step comes due at once.
func ownerAndAddedTask(t *testing.T, pool *pgxpool.Pool, engine *Engine, apply func(string, intake.Fact) intake.Result) (record.Issue, record.ChildrenWait) {
	t.Helper()
	root := stepRoot(t, pool, phase.Reviewing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer:a", "reviewer"}, agents: []claim.Agent{"impl-a", "reviewer"},
			state: record.TaskRunning, place: stepPlace(2)},
		planTask{id: "z", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"a"}, state: record.TaskWaiting})
	seedTaskPRs(t, pool, root.Key, "a")
	mirrorChild(t, pool, cwChild, root.Key, "todo", 1)
	wait := cwOwnedWait(t, pool, root.Key, "a", phase.Reviewing, phase.AwaitingChildren, "in_progress")
	mustTake(t, "version 2", apply("version-2", laterVersion(t, root.Key, root.Generation, 2,
		keyed(t, "a", "", []string{"implementer:a", "reviewer"}), keyed(t, "f", "", []string{"implementer:f"}),
		keyed(t, "z", "", []string{"tester"}, "a", "f"))))
	return root, wait
}

// The start of the task whose start its issue's wait on open Dispatch children holds, the wait's
// owner, waits for the return out of awaiting_children, and the join of a task the wait does not
// hold runs as it would with no child open: a plan of several tasks has its starts held by no
// unbound child (unboundChildrenHold), and no task inherits the owner's wait
// (record.StartHeldByChildren). Version 2 adds f beside the owner a:
//
//   - an unrelated task joins and starts while the child is open: f's step waits for its join, the
//     join is queued (task_branch), and its end starts f's implementer once, while the child is
//     still open and a's reviewer starts nothing;
//   - the owner's start waits for the return: once the child is done, the return starts a's
//     reviewer once, and neither queues f's join again nor starts f a second time.
//
// The fault it catches is a blanket gate of an unbound child over a plan of several tasks,
// under which f's start is held and its join never queued while the child is open.
func TestTheEndOfAJoinForATaskHeldByChildrenStartsNothingUntilReturn(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root, wait := ownerAndAddedTask(t, pool, engine, applyFactsRaw(t, pool, engine))

	t.Run("an unrelated task joins and starts while the child is open", func(t *testing.T) {
		if rows := joinRowsOf(t, pool, root.Key); !slices.Equal(rows, []string{"f at 1"}) {
			t.Fatalf("the task_branch rows of %s while the child is open = %v, want f's join alone: f inherits no wait", root.Key, rows)
		}
		assertWaits(t, tasksOf(t, pool, engine, root.Key), "f", stepPlace(1), record.StepWaitJoin)

		joinEnds(t, pool, engine, root.Key, "f")

		if starts := startsOfTask(t, pool, root.Key, claim.RoleImplementer, "f"); len(starts) != 1 {
			t.Fatalf("f's implementer's starts after its join ended while the child is open = %+v, want one", starts)
		}
		if reviews := roleStartsOf(t, pool, root.Key, claim.RoleReviewer); len(reviews) != 0 {
			t.Fatalf("the reviewer's starts while the child is open = %+v, want none: a's start waits", reviews)
		}
		if got := storedIssue(t, pool, root.Key); !sameOwnedWait(got.ChildrenWait, &wait) {
			t.Fatalf("%s while the child is open holds %+v, want a's wait unchanged: %+v", root.Key, got.ChildrenWait, wait)
		}
	})
	t.Run("the owner's start waits for the return", func(t *testing.T) {
		returnsFromChildren(t, pool, engine, root.Key)

		if reviews := startsOfTask(t, pool, root.Key, claim.RoleReviewer, "a"); len(reviews) != 1 {
			t.Fatalf("a's reviewer's starts after the return = %+v, want one", reviews)
		}
		if starts := startsOfTask(t, pool, root.Key, claim.RoleImplementer, "f"); len(starts) != 1 {
			t.Fatalf("f's implementer's starts after the return = %+v, want the one it had", starts)
		}
		if rows := joinRowsOf(t, pool, root.Key); !slices.Equal(rows, []string{"f at 1"}) {
			t.Fatalf("the task_branch rows of %s after the return = %v, want f's one join: the return queues none again", root.Key, rows)
		}
	})
}

// A move that opens a generation clears the wait on open children with its owner, so the plan
// carried to the new generation holds no held start and every task of it joins as it would with no
// child open: version 2 adds f beside the owner a, whose join is queued at generation 1 and has
// not ended, and the re-admission of the issue clears the wait and carries its run to generation 2
// (record.Store.CarryPlan). The settle of that fact has the workflow core join its carried waits
// (joinCarried), which queues f's join at generation 2:
//
//   - an unrelated task at a new generation joins and starts while the child is open: the end of
//     that join starts f's implementer once, the child still open, and a at generation 2 stands at
//     its own reviewer's step under no wait;
//   - no wait carries to the new generation: the return out of awaiting_children finds no wait,
//     starts no reviewer of a, and starts f no second time.
//
// The faults it catches: a blanket gate of an unbound child, under which f's join is never queued
// at generation 2, and a generation advance that carries the wait to a's same-named task,
// under which a stands in awaiting_children at generation 2.
func TestAStartHeldByChildrenQueuesNoJoinAtANewGenerationUntilReturnFromChildren(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root, _ := ownerAndAddedTask(t, pool, engine, applyFactsRaw(t, pool, engine))
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, root.Key)
		if err != nil {
			return err
		}
		next := *issue
		next.Generation++
		next.SetChildrenWait(nil)
		if err := engine.store.CarryPlan(ctx, tx, root.Key, issue.Generation, next.Generation, true); err != nil {
			return err
		}
		return recordtest.WriteIssue(ctx, tx, engine.store, next)
	})
	seedRunAt(t, pool, root.Key, root.Generation+1, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2},
		wakeTokenOf(t, root.Key, claim.RoleReviewer), record.RunEntry{}, stepClock, true)
	at := fmt.Sprintf("f at %d", root.Generation+1)

	t.Run("an unrelated task at a new generation joins and starts while the child is open", func(t *testing.T) {
		if rows := joinRowsOf(t, pool, root.Key); !slices.Contains(rows, at) {
			t.Fatalf("the task_branch rows of %s after its re-admission = %v, want %s: f's join queued at the generation it runs at", root.Key, rows, at)
		}
		onTask(t, pool, engine, root.Key, "a", func(_ context.Context, _ pgx.Tx, s TaskScope) error {
			if s.issue.ChildrenWait != nil || s.at() == phase.AwaitingChildren {
				t.Fatalf("task a at generation %d stands in %s under %+v, want its own reviewer's step under no wait", root.Generation+1, s.at(), s.issue.ChildrenWait)
			}
			return nil
		})

		joinEnds(t, pool, engine, root.Key, "f")

		if starts := startsOfTask(t, pool, root.Key, claim.RoleImplementer, "f"); len(starts) != 1 {
			t.Fatalf("f's implementer's starts after its join at generation %d ended = %+v, want one, while the child is open", root.Generation+1, starts)
		}
	})
	t.Run("no wait carries to the new generation", func(t *testing.T) {
		returnsFromChildren(t, pool, engine, root.Key)

		if reviews := startsOfTask(t, pool, root.Key, claim.RoleReviewer, "a"); len(reviews) != 0 {
			t.Fatalf("a's reviewer's starts after the return = %+v, want none: the wait went with generation %d", reviews, root.Generation)
		}
		if starts := startsOfTask(t, pool, root.Key, claim.RoleImplementer, "f"); len(starts) != 1 {
			t.Fatalf("f's implementer's starts after the return = %+v, want the one it had", starts)
		}
	})
}
