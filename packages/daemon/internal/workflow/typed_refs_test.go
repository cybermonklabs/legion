package workflow

import (
	"context"
	"maps"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// openRunOfScope is the run the scope of task of key holds as the engine reads it (Engine.scopeOf,
// which attaches the open run of the task's place), failing t unless it is the stored, open run 1 of
// that task at place.
func openRunOfScope(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, task string, place record.TaskPlace) record.StepRef {
	t.Helper()
	var ref record.StepRef
	onTask(t, pool, engine, key, task, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		if s.run == (record.StepRef{}) {
			t.Fatalf("the scope of task %s of %s holds no run after its first start", task, key)
		}
		run, found, err := engine.store.Run(ctx, tx, s.run)
		if err != nil {
			return err
		}
		if s.run.Task() != s.taskID || s.run.Place() != place.StepPlace(task) || s.run.Starts() != 1 || !found || run.Ref != s.run || run.Mark != record.RunOpen {
			t.Fatalf("the first start of task %s of %s left the reference %+v and the stored run %+v (found %t), want the open run 1 of %+v at %+v",
				task, key, s.run, run, found, s.taskID, place)
		}
		ref = s.run
		return nil
	})
	return ref
}

// A task operation takes the task's stored identity and no run, so each works before the task's
// first run, and only a start issues a run's reference. Tasks x and y each have one step of the
// implementer keyed k, and z, a reviewer's, needs both. The gate's opening (startReady) is x's first
// start: it inserts one run, x's run 1, which the scope of x then holds. y's step waits for k, so y
// stands at its first step with no run. y is held there for the escalation, as an earlier release's
// hold left it (recordtest.SeedHeldTask: no writer of this release holds a task), and released
// there in the same fact, with no run: running again with no hold reason, its step still waiting
// for its agent, and its pull request read through its task before any run. x's pass hands k on,
// and that start is y's first: it inserts y's run 1, whose reference reads the pull request that
// run names, and ends. z is stopped before its first run: stopped at no act for its reason.
// No hold, release or stop adds a run.
//
// The fault it catches is a task operation that needs a run's reference, which refuses or skips a
// task that has not run yet (its control: stopTask returning at once for a scope with no run).
func TestTaskOperationsBeforeTheFirstRun(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _ := waitEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedKeyed(t, pool, root.Key, root.Generation,
		keyedTask{id: "x", steps: []string{"implementer:k"}, state: record.TaskWaiting},
		keyedTask{id: "y", steps: []string{"implementer:k"}, state: record.TaskWaiting},
		keyedTask{id: "z", steps: []string{"reviewer"}, needs: []string{"x", "y"}, state: record.TaskWaiting})
	runs := func() map[string]string {
		t.Helper()
		rows, err := startRows(t.Context(), pool)
		if err != nil {
			t.Fatalf("read the runs: %v", err)
		}
		return rows
	}
	unchanged := func(op string, before map[string]string) {
		t.Helper()
		if after := runs(); !maps.Equal(after, before) {
			t.Fatalf("%s left the runs %v, want %v: it creates no run", op, after, before)
		}
	}
	step1 := stepPlace(1)
	xAt, yAt := root.Key+" x step 1", root.Key+" y step 1"
	if before := runs(); len(before) != 0 {
		t.Fatalf("the stored tasks of %s start with the runs %v, want none", root.Key, before)
	}

	firstStep(t, pool, engine, root.Key)

	if got, want := runs(), map[string]string{xAt: "1 open of 1 runs"}; !maps.Equal(got, want) {
		t.Fatalf("the gate's opening left the runs %v, want %v: x's first start inserts one run", got, want)
	}
	tasks := tasksOf(t, pool, engine, root.Key)
	assertWaits(t, tasks, "x", step1, record.StepWaitNone)
	assertWaits(t, tasks, "y", step1, record.StepWaitAgent)
	assertTask(t, tasks, "z", record.TaskWaiting, record.TaskPlace{})
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Implementing {
		t.Fatalf("%s after its gate opened stands in %s, want implementing", root.Key, issue.Phase)
	}
	xRef := openRunOfScope(t, pool, engine, root.Key, "x", step1)
	yBranch := tasks["y"].Branch
	if yBranch == "" || yBranch == tasks["x"].Branch {
		t.Fatalf("the gate's opening gave y the branch %q and x %q, want a branch of y's own", yBranch, tasks["x"].Branch)
	}
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 43,
		Branch: yBranch, HeadSHA: "head-y", Failing: []string{}})

	beforeHold := runs()
	onTask(t, pool, engine, root.Key, "y", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		if s.run != (record.StepRef{}) || s.taskID != storedTaskID(t, tx, engine.store, root.Key, root.Generation, "y") {
			t.Fatalf("the scope of y before its first run holds the run %+v and the task %+v, want no run and y's stored identity", s.run, s.taskID)
		}
		if got, err := engine.store.PullRequestOfTask(ctx, tx, s.taskID); err != nil || got == nil || got.Number != 43 {
			t.Fatalf("PullRequestOfTask of y before a run = %+v, %v; want #43", got, err)
		}
		if got, err := engine.store.PullRequestRowOfTask(ctx, tx, s.taskID); err != nil || got == nil || got.Number != 43 {
			t.Fatalf("PullRequestRowOfTask of y before a run = %+v, %v; want #43", got, err)
		}
		before, err := engine.store.Runs(ctx, tx, []string{root.Key})
		if err != nil {
			return err
		}
		stands := func(op string, state record.TaskState, reason record.HoldReason) {
			t.Helper()
			stored, err := engine.store.Plan(ctx, tx, root.Key, root.Generation)
			if err != nil {
				t.Fatalf("read the plan of %s after %s: %v", root.Key, op, err)
			}
			row, ok := stored.TaskOf("y")
			if !ok || row.State != state || row.Place != step1 || row.HoldReason != reason || row.StepWait != record.StepWaitAgent || s.run != (record.StepRef{}) {
				t.Fatalf("after %s y reads %+v (its scope's run %+v), want %s at step 1 for %q, its step waiting for its agent, with no run", op, row, s.run, state, reason)
			}
			if after, err := engine.store.Runs(ctx, tx, []string{root.Key}); err != nil || !reflect.DeepEqual(after, before) {
				t.Fatalf("%s left the runs %+v (%v), want %+v: it creates no run", op, after, err, before)
			}
		}
		if err := recordtest.SeedHeldTask(ctx, tx, s.taskID, record.HoldEscalated); err != nil {
			return err
		}
		stands("the hold of y", record.TaskHeld, record.HoldEscalated)
		if err := engine.store.ReleaseTask(ctx, tx, s.taskID); err != nil {
			return err
		}
		stands("the release of y", record.TaskRunning, "")
		return nil
	})
	unchanged("the hold and the release of y", beforeHold)
	tasks = tasksOf(t, pool, engine, root.Key)
	assertWaits(t, tasks, "y", step1, record.StepWaitAgent)
	if reason := tasks["y"].HoldReason; reason != "" {
		t.Fatalf("y after its release is held for %q, want no hold reason", reason)
	}

	taskMoves(t, pool, engine, root.Key, "x", TriggerImplementationReady, "")

	tasks = tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "x", record.TaskDone, step1)
	assertWaits(t, tasks, "y", step1, record.StepWaitNone)
	if got, want := runs(), map[string]string{xAt: "1 ended of 1 runs", yAt: "1 open of 1 runs"}; !maps.Equal(got, want) {
		t.Fatalf("x's pass left the runs %v, want %v: y's first start inserts one run", got, want)
	}
	yRef := openRunOfScope(t, pool, engine, root.Key, "y", step1)

	const why = "task z was stopped by its owner before its first run"
	beforeStop := runs()
	onTask(t, pool, engine, root.Key, "z", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		if s.run != (record.StepRef{}) {
			t.Fatalf("the scope of z before its first run holds the run %+v, want none", s.run)
		}
		refusal, err := engine.stopTask(ctx, tx, s, why, why, stepStopped, false)
		if err != nil {
			return err
		}
		if refusal != nil {
			t.Fatalf("the stop of z before its first run was refused: %s", refusal.Message)
		}
		return nil
	})
	unchanged("the stop of z", beforeStop)
	tasks = tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "z", record.TaskStopped, record.TaskPlace{})
	if reason := tasks["z"].StoppedReason; reason != why {
		t.Fatalf("z is stopped for %q, want %q", reason, why)
	}
	assertWaits(t, tasks, "y", step1, record.StepWaitNone)

	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx := t.Context()
		if got, err := engine.store.PullRequestOfRun(ctx, tx, yRef); err != nil || got == nil || got.Number != 43 {
			t.Fatalf("PullRequestOfRun of y's first reference = %+v, %v; want #43", got, err)
		}
		if got, err := engine.store.PullRequestRowOfRun(ctx, tx, yRef); err != nil || got == nil || got.Number != 43 {
			t.Fatalf("PullRequestRowOfRun of y's first reference = %+v, %v; want #43", got, err)
		}
		if got, err := engine.store.PullRequestOfRun(ctx, tx, xRef); err != nil || got == nil || got.Number != 42 {
			t.Fatalf("PullRequestOfRun of x's first reference = %+v, %v; want #42", got, err)
		}
		if got, found, err := engine.store.Run(ctx, tx, xRef); err != nil || !found || got.Ref != xRef || got.Mark != record.RunEnded {
			t.Fatalf("Run of x's first reference = %+v, %t, %v; want that run, ended by x's pass", got, found, err)
		}
		if got, ended, err := engine.store.EndRun(ctx, tx, yRef, ""); err != nil || !ended || got.Ref != yRef || got.Mark != record.RunEnded {
			t.Fatalf("EndRun of y's first reference = %+v, %t, %v; want that run ended", got, ended, err)
		}
		return nil
	})
}
