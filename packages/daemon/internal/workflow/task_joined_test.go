package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// joinWaits plants a legacy branch-preparation wait on a running task and returns its attempt.
func joinWaits(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, task string) int {
	t.Helper()
	var attempt int
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		attempt, err = recordtest.SeedLegacyJoinWait(t.Context(), tx, key, generation, task, stepClock)
		return err
	})
	return attempt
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

func TestAnObsoletePreparationResultDoesNotRepeatACarriedStart(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _ := waitEngine()
	root := stepRoot(t, pool, phase.Testing)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"tester"}, agents: []claim.Agent{"test-d"}, needs: []string{"c"}, state: record.TaskRunning, place: stepPlace(1)})
	seedTaskBranch(t, pool, root.Key, "d", "legion/"+root.Key+".d")
	attempt := joinWaits(t, pool, root.Key, root.Generation, "d")
	settleOnce(t, pool, engine, root.Key)

	tasks := tasksOf(t, pool, engine, root.Key)
	assertWaits(t, tasks, "d", stepPlace(1), record.StepWaitNone)
	if tasks["d"].JoinAttempt != attempt || len(joinRowsOf(t, pool, root.Key)) != 0 {
		t.Fatalf("recovering the carried start changed its attempt or enqueued branch preparation: %+v", tasks["d"])
	}
	starts := roleStartsOf(t, pool, root.Key, claim.RoleTester)
	if len(starts) != 1 {
		t.Fatalf("the tester's starts of %s = %+v, want d's one", root.Key, starts)
	}
	assertStartOf(t, starts[0], "d")
	counted := countedStarts(t, pool, root.Key, "d", stepPlace(1))
	apply := applyFactsRaw(t, pool, engine)
	fact := intake.TaskJoined{Issue: root.Key, Generation: root.Generation, Task: "d", Branch: tasks["d"].BranchOf(root.Key),
		Needs: []string{"c"}, Conflicts: []string{"c"}, Unmerged: true, Attempt: attempt}

	for _, id := range []string{"task-joined:1", "task-joined:2"} {
		joinFactSpent(t, "an obsolete preparation result", apply(id, fact))
		if starts := roleStartsOf(t, pool, root.Key, claim.RoleTester); len(starts) != 1 {
			t.Fatalf("after the end of d's join applied again as %s the tester's starts = %+v, want d's one", id, starts)
		}
		if again := countedStarts(t, pool, root.Key, "d", stepPlace(1)); again != counted {
			t.Fatalf("after the end of d's join applied again as %s d's step counts the starts %q, want %q", id, again, counted)
		}
	}
}

// Once a legacy wait is ready, its step still cannot take a busy agent.
func TestACarriedStartWhoseAgentIsBusyWaitsForTheAgent(t *testing.T) {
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

	settleOnce(t, pool, engine, root.Key)

	tasks := tasksOf(t, pool, engine, root.Key)
	assertWaits(t, tasks, "d", stepPlace(1), record.StepWaitAgent)
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleTester); len(starts) != 0 {
		t.Fatalf("the tester's starts of %s = %+v, want none: k runs m's step", root.Key, starts)
	}
	assertNothingStarted(t, pool, root.Key, "d", stepPlace(1))
}

func TestALegacyAttesterWaitKeepsItsLaterStepAndSavedStart(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"planner", "tester"}, agents: []claim.Agent{"planner-c", "test-c"}, needs: []string{"a"}, state: record.TaskWaiting})
	key, gen := f.issue.Key, f.issue.Generation
	const brief = "Review the corrected inputs without repeating the plan."
	start := record.WaitedStart{StartTask: brief, StartMovedBack: true, StepWaitFrom: phase.Testing}
	var attempt int
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), f.engine.store
		if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, gen, "c"), stepPlace(2), record.TaskRunning); err != nil {
			return err
		}
		var err error
		attempt, err = recordtest.SeedLegacyJoinWait(ctx, tx, key, gen, "c", stepClock)
		if err != nil {
			return err
		}
		return records.KeepWaitedStart(ctx, tx, key, gen, "c", start)
	})
	settleOnce(t, f.pool, f.engine, key)
	if c := tasksOf(t, f.pool, f.engine, key)["c"]; c.Place != stepPlace(2) || c.StepWait != record.StepWaitJoin ||
		c.JoinAttempt != attempt || c.StartTask != brief {
		t.Fatalf("while the input runs C = %+v; want its exact saved start still waiting at step 2, attempt %d", c, attempt)
	}
	assertNothingStarted(t, f.pool, key, "c", stepPlace(2))

	mustTake(t, "A's completed implementation", f.complete("a", claim.RoleImplementer, "impl-a", "", "a-report"))
	if c := tasksOf(t, f.pool, f.engine, key)["c"]; c.Place != stepPlace(2) || c.StepWait != record.StepWaitNone ||
		c.JoinAttempt != attempt || c.JoinedHead != "" || c.JoinedInputs["a"] != "head-a" {
		t.Fatalf("after the input passed C = %+v; want step 2 on head-a at unchanged attempt %d", c, attempt)
	}
	if starts := startsOfTask(t, f.pool, key, claim.RoleTester, "c"); len(starts) != 1 || !strings.Contains(starts[0].Task, brief) {
		t.Fatalf("C's tester starts = %+v; want one with its saved work", starts)
	}
	if starts := startsOfTask(t, f.pool, key, claim.RolePlanner, "c"); len(starts) != 0 {
		t.Fatalf("C repeated its planner instead of recovering the saved tester step: %+v", starts)
	}
	if rows := joinRowsOf(t, f.pool, key); len(rows) != 0 {
		t.Fatalf("recovering C's wait queued branch preparation: %v", rows)
	}
}

func TestAStoppedAttesterPinsUpdatedInputsAtANewAttempt(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a"}, state: record.TaskWaiting})
	key, gen := f.issue.Key, f.issue.Generation
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), f.engine.store
		task := storedTaskID(t, tx, records, key, gen, "c")
		if err := records.MoveTask(ctx, tx, task, stepPlace(1), record.TaskRunning); err != nil {
			return err
		}
		if err := records.SetJoinedHeads(ctx, tx, key, gen, "c", "old-c", map[string]string{"a": "old-a"}); err != nil {
			return err
		}
		if _, err := records.AdvanceJoinAttempt(ctx, tx, key, gen, "c"); err != nil {
			return err
		}
		return records.StopTask(ctx, tx, task, "review the repair")
	})
	onTask(t, f.pool, f.engine, key, "c", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return f.engine.startAtFirstStep(ctx, tx, s, "Read A's corrected revision.")
	})
	if c := tasksOf(t, f.pool, f.engine, key)["c"]; c.State != record.TaskRunning || c.StepWait != record.StepWaitNone ||
		c.JoinAttempt != 2 || c.JoinedHead != "" || c.JoinedInputs["a"] != "head-a" {
		t.Fatalf("restarted C = %+v; want it running on head-a at attempt 2 with no prepared head", c)
	}
	if starts := startsOfTask(t, f.pool, key, claim.RoleTester, "c"); len(starts) != 1 ||
		!strings.Contains(starts[0].Task, "a at `head-a`") || len(joinRowsOf(t, f.pool, key)) != 0 {
		t.Fatalf("restarted C's starts = %+v; want one that names head-a and no branch preparation", starts)
	}
}

// ownerAndAddedTask seeds the root whose task a, `implementer:a reviewer`, the owner of its wait
// on its open child, holds its start of reviewing at its step 2, the wait a released parent of one
// task held (cwOwnedWait), with z, which needs a, waiting; and gives version 2 of its plan, which
// adds f, `implementer:f tester:check-f`, needing nothing, z needing a and f. f's first step
// comes due at once.
func ownerAndAddedTask(t *testing.T, pool *pgxpool.Pool, engine *Engine, apply func(string, intake.Fact) intake.Result) (record.Issue, record.ChildrenWait) {
	t.Helper()
	root := stepRoot(t, pool, phase.Reviewing)
	zSteps := []string{"implementer:z", "tester:check-z"}
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer:a", "reviewer"}, agents: []claim.Agent{"impl-a", "reviewer"},
			state: record.TaskRunning, place: stepPlace(2)},
		planTask{id: "z", steps: zSteps, agents: []claim.Agent{"impl-z", "test-z"}, needs: []string{"a"}, state: record.TaskWaiting})
	seedTaskPRs(t, pool, root.Key, "a")
	mirrorChild(t, pool, cwChild, root.Key, "todo", 1)
	wait := cwOwnedWait(t, pool, root.Key, "a", phase.Reviewing, phase.AwaitingChildren, "in_progress")
	mustTake(t, "version 2", apply("version-2", laterVersion(t, root.Key, root.Generation, 2,
		keyed(t, "a", "", []string{"implementer:a", "reviewer"}), keyed(t, "f", "", []string{"implementer:f", "tester:check-f"}),
		keyed(t, "z", "", zSteps, "a", "f"))))
	return root, wait
}

func TestAnUnrelatedImplementationTaskStartsWhileTheOwnerWaitsForChildren(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root, wait := ownerAndAddedTask(t, pool, engine, applyFactsRaw(t, pool, engine))

	t.Run("only f starts while the child is open", func(t *testing.T) {
		if rows := joinRowsOf(t, pool, root.Key); len(rows) != 0 {
			t.Fatalf("while the child is open, got branch preparation rows %v; want none", rows)
		}
		assertWaits(t, tasksOf(t, pool, engine, root.Key), "f", stepPlace(1), record.StepWaitNone)

		if starts := startsOfTask(t, pool, root.Key, claim.RoleImplementer, "f"); len(starts) != 1 {
			t.Fatalf("f's implementer starts while the child is open = %+v, want one", starts)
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
		if rows := joinRowsOf(t, pool, root.Key); len(rows) != 0 {
			t.Fatalf("after the return, got branch preparation rows %v; want none", rows)
		}
	})
}

func TestAnUnrelatedImplementationStartIsNotRepeatedWhenTheChildWaitDoesNotCarry(t *testing.T) {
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
	t.Run("f's existing start does not repeat at the new generation", func(t *testing.T) {
		if rows := joinRowsOf(t, pool, root.Key); len(rows) != 0 {
			t.Fatalf("after re-admission, got branch preparation rows %v; want none", rows)
		}
		onTask(t, pool, engine, root.Key, "a", func(_ context.Context, _ pgx.Tx, s TaskScope) error {
			if s.issue.ChildrenWait != nil || s.at() == phase.AwaitingChildren {
				t.Fatalf("task a at generation %d stands in %s under %+v, want its own reviewer's step under no wait", root.Generation+1, s.at(), s.issue.ChildrenWait)
			}
			return nil
		})

		assertWaits(t, tasksOf(t, pool, engine, root.Key), "f", stepPlace(1), record.StepWaitNone)
		if starts := startsOfTask(t, pool, root.Key, claim.RoleImplementer, "f"); len(starts) != 1 {
			t.Fatalf("f's total implementer starts across generations = %+v, want the initial one", starts)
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
