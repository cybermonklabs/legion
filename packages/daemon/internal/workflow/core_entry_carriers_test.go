package workflow

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// readyEventsKept counts the core_events rows the runner keeps under the keys of the ready events
// (workflowcore.ReadyKey, ReadyFirstStartKey): a spent key would leave one, and its event again would
// be answered from it, never reaching the core.
func readyEventsKept(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `select count(*) from core_events where key like 'ready:%' or key like 'ready-first-start:%'`).Scan(&n); err != nil {
		t.Fatalf("count the kept ready events: %v", err)
	}
	return n
}

// The workflow core selects the ready tasks from the record's stored rows, at the triggers that
// made them ready, and the engine writes only the starts it selects.
//
//   - The gate's opening starts the tasks whose stored needs are done, their joins queued in task key
//     order whatever order the rows were written in; a task whose need left, or names no task of
//     the plan, waits; and no finished task starts again.
//   - A version's selection runs after its stopped tasks: a done need lets its dependent start on
//     every plan, a passed need only on a plan that attests. A changed stopped task that needs a task
//     waits at no act, its pass raised and its stop's reason gone, and the same selection starts it
//     where its need lets it, as an ordinary first start that names the version's reason; a stopped
//     task the version does not change stays stopped.
//   - A settle that made no task pass starts nothing, even of a task whose needs are done.
//   - The ready event spends no key: its replay reaches the core, which starts nothing again, and a
//     later trigger under the same key starts the task it made ready, once.
//
// The faults it catches: a need that left or a passed need on an earlier plan letting a task start,
// selection out of key order, a restart that judges its needs itself, a settle that selects without
// a completion, and a ready key that is spent.
func TestReadySelectionUsesStoredNeedsAndTrigger(t *testing.T) {
	t.Parallel()
	t.Run("the gate starts only tasks whose stored needs are done", func(t *testing.T) {
		t.Parallel()
		pool, engine := migratedPool(t), returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
		// Legacy rows read at the gate's opening, rather than a plan registration that takes no missing need.
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "z", steps: []string{"implementer:z"}, agents: []claim.Agent{"impl-z"}, needs: []string{"done"}, state: record.TaskWaiting},
			planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, needs: []string{"done"}, state: record.TaskWaiting},
			planTask{id: "done", steps: []string{"implementer:done"}, agents: []claim.Agent{"impl-done"}, state: record.TaskDone, place: stepPlace(1)},
			planTask{id: "left", steps: []string{"implementer:left"}, agents: []claim.Agent{"impl-left"}, state: record.TaskLeft, place: stepPlace(1)},
			planTask{id: "needs-left", steps: []string{"implementer:needs-left"}, agents: []claim.Agent{"impl-needs-left"}, needs: []string{"left"},
				state: record.TaskWaiting},
			planTask{id: "needs-missing", steps: []string{"implementer:needs-missing"}, agents: []claim.Agent{"impl-needs-missing"},
				needs: []string{"missing"}, state: record.TaskWaiting},
			planTask{id: "finish", steps: []string{"implementer:finish"}, agents: []claim.Agent{"impl-finish"},
				needs: []string{"a", "z", "needs-left", "needs-missing"}, state: record.TaskWaiting})
		seedTaskBranch(t, pool, root.Key, "done", claim.IssueBranch(root.Key))
		seedTaskBranch(t, pool, root.Key, "left", claim.IssueBranch(root.Key)+".left")

		firstStepRaw(t, pool, engine, root.Key)

		tasks := tasksOf(t, pool, engine, root.Key)
		assertWaits(t, tasks, "a", stepPlace(1), record.StepWaitJoin)
		assertWaits(t, tasks, "z", stepPlace(1), record.StepWaitJoin)
		if got, want := joinRowsOf(t, pool, root.Key), []string{"a at 1", "z at 1"}; !slices.Equal(got, want) {
			t.Errorf("the gate's opening queued joins %v, want %v in task key order", got, want)
		}
		assertTask(t, tasks, "done", record.TaskDone, stepPlace(1))
		assertTask(t, tasks, "left", record.TaskLeft, stepPlace(1))
		assertTask(t, tasks, "needs-missing", record.TaskWaiting, record.TaskPlace{})
		assertTask(t, tasks, "needs-left", record.TaskWaiting, record.TaskPlace{})
	})
	for _, tc := range []struct {
		name    string
		pool    func(*testing.T) *pgxpool.Pool
		attests bool
		joins   []string
	}{
		{name: "a version's selection on an earlier plan", pool: migratedPool, joins: []string{"needs-done at 1"}},
		{name: "a version's selection on a plan that attests", pool: attestationPool, attests: true,
			joins: []string{"needs-done at 1", "needs-passed at 1", "restart at 1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine := tc.pool(t), returnEngine()
			root := stepRoot(t, pool, phase.Implementing)
			seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "active", steps: []string{"implementer:active"}, agents: []claim.Agent{"impl-active"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "done", steps: []string{"implementer:done"}, agents: []claim.Agent{"impl-done"}, state: record.TaskDone, place: stepPlace(1)},
				planTask{id: "passed", steps: []string{"implementer:passed"}, agents: []claim.Agent{"impl-passed"}, state: record.TaskPassed, place: stepPlace(1)},
				planTask{id: "parked", steps: []string{"implementer:parked"}, agents: []claim.Agent{"impl-parked"}, needs: []string{"done"}, state: record.TaskWaiting},
				planTask{id: "restart", steps: []string{"implementer:restart"}, agents: []claim.Agent{"impl-restart"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "finish", steps: []string{"implementer:finish"}, agents: []claim.Agent{"impl-finish"},
					needs: []string{"active", "parked", "passed", "restart"}, state: record.TaskWaiting})
			issueBranch := claim.IssueBranch(root.Key)
			seedTaskBranch(t, pool, root.Key, "active", issueBranch)
			for _, id := range []string{"done", "passed", "restart"} {
				seedTaskBranch(t, pool, root.Key, id, issueBranch+"."+id)
			}
			stopTasks(t, pool, root.Key, root.Generation, "parked", "restart")
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return record.NewStore().MarkRunStarted(t.Context(), tx, root.Key, root.Generation, root.Tree, stepClock, true)
			})
			if tc.attests {
				assertAttestationRun(t, pool, root.Key, root.Generation)
			}

			given := laterVersion(t, root.Key, root.Generation, 2, block("active", ""), block("done", ""), block("passed", ""),
				block("restart", " Again.", "passed"), block("needs-passed", "", "passed"), block("needs-done", "", "done"),
				block("parked", "", "done"), block("finish", "", "active", "parked", "needs-done", "needs-passed", "restart"))
			mustTake(t, "version 2", applyFactsRaw(t, pool, engine)("version-2", given))

			tasks := tasksOf(t, pool, engine, root.Key)
			assertTask(t, tasks, "parked", record.TaskStopped, record.TaskPlace{})
			assertWaits(t, tasks, "needs-done", stepPlace(1), record.StepWaitJoin)
			if got := joinRowsOf(t, pool, root.Key); !slices.Equal(got, tc.joins) {
				t.Errorf("version 2 queued joins %v, want %v", got, tc.joins)
			}
			restarted := tasks["restart"]
			if restarted.Counts.Pass != 1 || restarted.StoppedReason != "" {
				t.Errorf("restart after version 2 has pass %d and stop reason %q, want pass 1 and no stop reason", restarted.Counts.Pass, restarted.StoppedReason)
			}
			if !tc.attests {
				assertTask(t, tasks, "needs-passed", record.TaskWaiting, record.TaskPlace{})
				assertTask(t, tasks, "restart", record.TaskWaiting, record.TaskPlace{})
				return
			}
			assertWaits(t, tasks, "needs-passed", stepPlace(1), record.StepWaitJoin)
			assertWaits(t, tasks, "restart", stepPlace(1), record.StepWaitJoin)
			if restarted.StartMovedBack || restarted.StepWaitFrom != phase.Admitted ||
				!strings.Contains(restarted.StartReason, "the owner gave version 2 of the plan while task restart was stopped") {
				t.Fatalf("restart saved %+v, want the ordinary first start of a task waiting at no act, naming the version's reason", restarted.WaitedStart)
			}
		})
	}
	t.Run("a settle that made no task pass starts nothing", func(t *testing.T) {
		t.Parallel()
		pool, engine := migratedPool(t), returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskWaiting})
		onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			return engine.store.DeleteHandover(ctx, tx, issue.Key)
		})
		assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskWaiting, record.TaskPlace{})
		if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 0 {
			t.Fatalf("a settle before the gate's opening started %+v, want nothing: no task passed", starts)
		}
	})
	t.Run("the ready event spends no key", func(t *testing.T) {
		t.Parallel()
		pool, engine := migratedPool(t), returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
			planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, needs: []string{"a"}, state: record.TaskWaiting},
			planTask{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"impl-c"}, needs: []string{"x"}, state: record.TaskWaiting},
			planTask{id: "x", steps: []string{"implementer:x"}, agents: []claim.Agent{"impl-x"}, state: record.TaskRunning, place: stepPlace(1)})
		seedTaskBranch(t, pool, root.Key, "a", claim.IssueBranch(root.Key))
		seedTaskBranch(t, pool, root.Key, "x", claim.IssueBranch(root.Key)+".x")
		ready := func() {
			t.Helper()
			onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
				return engine.ready(ctx, tx, issue, coreworkflow.ReadyVersion, "", "", "", "the plan has waiting tasks")
			})
		}
		ready()
		ready()
		if got, want := joinRowsOf(t, pool, root.Key), []string{"b at 1"}; !slices.Equal(got, want) {
			t.Fatalf("two applies of the same ready event queued joins %v, want %v: b once, c waiting for x", got, want)
		}
		if kept := readyEventsKept(t, pool); kept != 0 {
			t.Fatalf("the runner kept %d ready events, want none: a ready key names its event for tracing alone", kept)
		}
		execSQL(t, pool, `update plan_tasks set state = 'done' where issue = $1 and task = 'x'`, root.Key)
		ready()
		if got, want := joinRowsOf(t, pool, root.Key), []string{"b at 1", "c at 1"}; !slices.Equal(got, want) {
			t.Fatalf("the ready event under the same key once x is done queued joins %v, want %v: c once, b not again", got, want)
		}
	})
}

// A ready task's first start keeps its sequence, the core deciding each part and the engine writing
// it.
//
//   - A gate whose ready tasks all name a lost first role stops each, with no branch, and writes no
//     plan node, no opening notice and no start.
//   - A ready task with needs whose first role is lost stops with no branch and no join.
//   - A stopped task that needs a task, restarted by a version, waits at no act until its need's
//     pass, and the core's selection at that pass starts it: its first join is queued then, once.
//   - The ready_first_start event spends no key either: its replay reaches the core, which starts
//     nothing again once the task moved.
//
// The faults it catches: stopping a lost role after its branch, a restart that starts a task before
// its need passed, an engine pass that selects nothing, and a ready_first_start key that is spent.
func TestReadyStartPreservesFirstStartSequence(t *testing.T) {
	t.Parallel()
	t.Run("the gate with only lost first roles writes no opening", func(t *testing.T) {
		t.Parallel()
		pool, engine := migratedPool(t), lostChecker()
		root := stepRoot(t, pool, phase.Admitted)
		seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"checker"}, agents: []claim.Agent{"checker-a"}, state: record.TaskWaiting},
			planTask{id: "b", steps: []string{"checker"}, agents: []claim.Agent{"checker-b"}, state: record.TaskWaiting},
			planTask{id: "finish", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
		loseCheckersModel(t, pool, root.Key)

		firstStepRaw(t, pool, engine, root.Key)

		tasks := tasksOf(t, pool, engine, root.Key)
		for _, id := range []string{"a", "b"} {
			if task := tasks[id]; task.State != record.TaskStopped || task.StoppedReason == "" || task.Branch != "" {
				t.Errorf("lost task %s stands %+v, want a stopped task with a reason and no branch", id, task)
			}
		}
		if notices := noticesOf(t, pool, root.Key, "task-stopped"); len(notices) != 2 {
			t.Errorf("stop notices = %+v, want one for each lost task", notices)
		}
		if notices := noticesOf(t, pool, root.Key, "phase-finished"); len(notices) != 0 {
			t.Errorf("the gate sent opening notices %+v but started no task", notices)
		}
		if rows := rowsSince(t, pool, root.Key, string(record.OutboxKindPlanRecord), 0); len(rows) != 0 {
			t.Errorf("the gate queued plan records %+v but started no task", rows)
		}
		if starts := superviseRowsOf(t, pool, root.Key, "start"); len(starts) != 0 {
			t.Errorf("the gate queued starts %+v though every ready first role is lost", starts)
		}
	})
	t.Run("a ready task with needs whose first role is lost stops with no branch or join", func(t *testing.T) {
		t.Parallel()
		pool, engine := migratedPool(t), lostChecker()
		root := stepRoot(t, pool, phase.Implementing)
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "b", steps: []string{"checker"}, agents: []claim.Agent{"checker"}, needs: []string{"x"}, state: record.TaskWaiting},
			planTask{id: "c", steps: []string{"tester:c"}, agents: []claim.Agent{"test-c"}, needs: []string{"a", "b"}, state: record.TaskWaiting},
			planTask{id: "x", steps: []string{"reviewer:x"}, agents: []claim.Agent{"rev-x"}, state: record.TaskRunning, place: stepPlace(1)})
		loseCheckersModel(t, pool, root.Key)

		taskMoves(t, pool, engine, root.Key, "x", TriggerReviewApproved, "")

		b := tasksOf(t, pool, engine, root.Key)["b"]
		if b.State != record.TaskStopped || b.Branch != "" {
			t.Fatalf("b after x's pass stands %s on branch %q, want stopped with no branch", b.State, b.Branch)
		}
		if rows := joinRowsOf(t, pool, root.Key); len(rows) != 0 {
			t.Fatalf("the lost role's stop queued joins %v, want none", rows)
		}
	})
	t.Run("a restarted task that needs a task starts at its need's pass", func(t *testing.T) {
		t.Parallel()
		pool, engine := migratedPool(t), returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "x", steps: []string{"reviewer:x"}, agents: []claim.Agent{"rev-x"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "r", steps: []string{"implementer:r"}, agents: []claim.Agent{"impl-r"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "z", steps: []string{"implementer:z"}, agents: []claim.Agent{"impl-z"}, needs: []string{"r", "x"}, state: record.TaskWaiting})
		seedTaskBranch(t, pool, root.Key, "x", claim.IssueBranch(root.Key))
		seedTaskBranch(t, pool, root.Key, "r", claim.IssueBranch(root.Key)+".r")
		stopTasks(t, pool, root.Key, root.Generation, "r")
		seedRecord(t, pool, func(tx pgx.Tx) error {
			return record.NewStore().MarkRunStarted(t.Context(), tx, root.Key, root.Generation, root.Tree, stepClock, true)
		})
		mustTake(t, "version 2", applyFactsRaw(t, pool, engine)("version-2", laterVersion(t, root.Key, root.Generation, 2,
			roleBlock("x", "reviewer", ""), roleBlock("r", "implementer", " Again.", "x"), roleBlock("z", "implementer", "", "r", "x"))))

		r := tasksOf(t, pool, engine, root.Key)["r"]
		if r.State != record.TaskWaiting || r.Counts.Pass != 1 || r.StoppedReason != "" {
			t.Fatalf("r after version 2 = %s with pass %d stopped for %q, want waiting at no act, pass 1, no stop's reason", r.State, r.Counts.Pass, r.StoppedReason)
		}
		if rows := joinRowsOf(t, pool, root.Key); len(rows) != 0 {
			t.Fatalf("version 2 queued joins %v before x passed, want none", rows)
		}

		taskMovesRaw(t, pool, engine, root.Key, "x", TriggerReviewApproved, "")

		assertWaits(t, tasksOf(t, pool, engine, root.Key), "r", stepPlace(1), record.StepWaitJoin)
		if got, want := joinRowsOf(t, pool, root.Key), []string{"r at 1"}; !slices.Equal(got, want) {
			t.Fatalf("x's pass queued joins %v, want %v", got, want)
		}
	})
	t.Run("the ready_first_start event spends no key", func(t *testing.T) {
		t.Parallel()
		pool, engine := migratedPool(t), returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
			planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, needs: []string{"a"}, state: record.TaskWaiting})
		seedTaskBranch(t, pool, root.Key, "a", claim.IssueBranch(root.Key))
		first := func() {
			t.Helper()
			onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
				return engine.coreEvents.ReadyFirstStart(ctx, tx, issue.Key, coreworkflow.ReadyFirstStart{Task: "b", Source: coreworkflow.ReadyVersion},
					record.TaskPlace{})
			})
		}
		onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			s, err := engine.scopeOf(ctx, tx, issue, "b")
			if err != nil {
				return err
			}
			return engine.startTaskCopy(ctx, tx, &s)
		})
		first()
		first()
		if got, want := joinRowsOf(t, pool, root.Key), []string{"b at 1"}; !slices.Equal(got, want) {
			t.Fatalf("two applies of b's first start queued joins %v, want %v", got, want)
		}
		if kept := readyEventsKept(t, pool); kept != 0 {
			t.Fatalf("the runner kept %d ready events, want none", kept)
		}
	})
}
