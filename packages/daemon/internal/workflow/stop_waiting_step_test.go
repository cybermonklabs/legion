package workflow

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// waitingSteps is a plan whose tasks y and d wait at their steps: task m runs its step of the
// implementer keyed k; task y's step, of agent k too, waits for k, and task d's step, which needs c,
// waits for its join. y's own tester, keyed y, attests y's work after it, so a version that changes
// y's text is no change of a task no step attests (plan.UnattestedSince). Task z, needing m, y and d
// and never started, is the plan's one task that no task needs, as intake requires
// (record.HoldPlanSinks), and each later version keeps such a z, with its own tester for the same
// reason. It answers the pool, the engine, the issue and the function that applies a fact.
func waitingSteps(t *testing.T) (*pgxpool.Pool, *Engine, record.Issue, func(string, intake.Fact) intake.Result) {
	t.Helper()
	pool := migratedPool(t)
	engine, _ := waitEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedKeyed(t, pool, root.Key, root.Generation,
		keyedTask{id: "c", steps: []string{"reviewer"}, state: record.TaskDone, place: stepPlace(1)},
		keyedTask{id: "m", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "y", steps: []string{"implementer:k", "tester:y"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "d", steps: []string{"tester"}, needs: []string{"c"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "z", steps: []string{"implementer", "tester:zt"}, needs: []string{"m", "y", "d"}, state: record.TaskWaiting})
	seedTaskBranch(t, pool, root.Key, "m", "legion/"+root.Key)
	seedTaskBranch(t, pool, root.Key, "y", "legion/"+root.Key+".y")
	seedTaskBranch(t, pool, root.Key, "d", "legion/"+root.Key+".d")
	seedRecord(t, pool, func(tx pgx.Tx) error {
		since := stepClock.Add(time.Second)
		return record.NewStore().SetStepWait(t.Context(), tx, root.Key, root.Generation, "y", record.StepWaitAgent, &since)
	})
	joinWaits(t, pool, root.Key, root.Generation, "d")
	return pool, engine, root, applyFactsRaw(t, pool, engine)
}

// stoppedWaiters is waitingSteps with tasks y and d stopped while their steps wait, as the owner
// stops them.
func stoppedWaiters(t *testing.T) (*pgxpool.Pool, *Engine, record.Issue, func(string, intake.Fact) intake.Result) {
	t.Helper()
	pool, engine, root, apply := waitingSteps(t)
	for _, task := range []string{"y", "d"} {
		joinFactSpent(t, "the stop of task "+task, apply("stop-"+task, ownersStop(t, issueOf(t, pool, engine, root.Key), task)))
	}
	return pool, engine, root, apply
}

// A stop of a step that waits ends its wait and stops no other step. Task m runs its step of the
// implementer keyed k; task y's step, of agent k too, waits for k, and task d's step, which needs
// c, waits for its join. The owner stops y and d: both are stopped and their rows hold no wait, no
// step_stop is queued (a step that waited was never delivered, so there is no process of it to
// stop), and m's step goes on, since k still does it. The end of d's join, which arrives after the
// stop, starts nothing, and so does the end of a join of a task a later version replaced. The end
// of d's join while d is held, its step still waiting for that join (a hold keeps the wait, as an
// earlier release's hold left it: recordtest.SeedHeldTask), starts nothing and leaves d held and
// waiting; after d's release, which keeps the wait too, the same end starts d's step. A later
// version that changes y and d starts each again at its first step, where each waits for its join,
// since each starts on a branch of its own: d again, and y, whose step waited for agent k.
//
// The faults it catches are a stop that keeps the wait, so the row of y still waits for agent k
// (its control: StopTask without the clearing of the wait, record's endsStepWait), and an end of a
// join that starts the step whatever the state of its task (its control: the guard of taskJoined
// without its check of the task's state, its wait, its branch and its needs, under which the end
// of d's join after the stop applies and the stopped task refuses its wait's end). At the rows
// after the stop and after a replacement, the guard's check of the task's state is never the only
// refusal: the stop ended d's wait, and the replacement removed d. The held row is the one where
// that check alone refuses the end; without it, the end applies and fails there, since the store
// ends the wait of a running task only (record's SetStepWait), and nothing starts.
func TestAStopOfAStepThatWaitsStartsNothingAndStopsNothingElse(t *testing.T) {
	t.Parallel()
	lateEnd := func(root record.Issue) intake.TaskJoined {
		return intake.TaskJoined{Issue: root.Key, Generation: root.Generation, Task: "d", Branch: "legion/" + root.Key + ".d", Needs: []string{"c"}, Attempt: 1}
	}
	t.Run("the stop and the end of a join after it", func(t *testing.T) {
		t.Parallel()
		pool, engine, root, apply := stoppedWaiters(t)

		tasks := tasksOf(t, pool, engine, root.Key)
		for _, task := range []string{"y", "d"} {
			assertTask(t, tasks, task, record.TaskStopped, stepPlace(1))
			if tasks[task].StepWait != record.StepWaitNone || tasks[task].StepWaitSince != nil {
				t.Fatalf("stopped task %s holds the wait for %q since %v, want none: a stop ends the wait of its step", task, tasks[task].StepWait, tasks[task].StepWaitSince)
			}
		}
		if stops := superviseRowsOf(t, pool, root.Key, "step_stop"); len(stops) != 0 {
			t.Fatalf("the stops of steps queued for %s = %+v, want none: neither step that waited was ever delivered", root.Key, stops)
		}
		assertWaits(t, tasks, "m", stepPlace(1), record.StepWaitNone)

		joinFactSpent(t, "the end of d's join after its stop", apply("task-joined:stopped", lateEnd(root)))

		if starts := roleStartsOf(t, pool, root.Key, claim.RoleTester); len(starts) != 0 {
			t.Fatalf("the tester's starts of %s after the end of d's join of a stopped task = %+v, want none", root.Key, starts)
		}
		assertTask(t, tasksOf(t, pool, engine, root.Key), "d", record.TaskStopped, stepPlace(1))
	})
	t.Run("the end of a join of a task held while its step waits", func(t *testing.T) {
		t.Parallel()
		pool, engine, root, apply := waitingSteps(t)
		seedRecord(t, pool, func(tx pgx.Tx) error {
			records := record.NewStore()
			return recordtest.SeedHeldTask(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, "d"), record.HoldEscalated)
		})
		heldAndWaiting := func(when string) {
			t.Helper()
			d := tasksOf(t, pool, engine, root.Key)["d"]
			if d.State != record.TaskHeld || d.Place != stepPlace(1) || d.StepWait != record.StepWaitJoin {
				t.Fatalf("task d %s stands %s at %+v and waits for %q, want held at step 1 with its step waiting for its join", when, d.State, d.Place, d.StepWait)
			}
		}
		heldAndWaiting("before the end of its join (the case's premise)")

		joinFactSpent(t, "the end of d's join while d is held", apply("task-joined:held", lateEnd(root)))

		if starts := roleStartsOf(t, pool, root.Key, claim.RoleTester); len(starts) != 0 {
			t.Fatalf("the tester's starts of %s after the end of d's join of a held task = %+v, want none", root.Key, starts)
		}
		heldAndWaiting("after the end of its join")

		// The release keeps the wait, so the same end of the join starts the step: the hold, not a
		// broken join, is what started nothing above.
		seedRecord(t, pool, func(tx pgx.Tx) error {
			records := record.NewStore()
			return records.ReleaseTask(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, "d"))
		})
		joinFactSpent(t, "the end of d's join after its release", apply("task-joined:released", lateEnd(root)))
		starts := roleStartsOf(t, pool, root.Key, claim.RoleTester)
		if len(starts) != 1 {
			t.Fatalf("the tester's starts of %s after the end of d's join of the released task = %+v, want d's one", root.Key, starts)
		}
		assertStartOf(t, starts[0], "d")
	})
	t.Run("a later version that replaces d", func(t *testing.T) {
		t.Parallel()
		pool, engine, root, apply := stoppedWaiters(t)

		mustTake(t, "version 2", apply("version-2", laterVersion(t, root.Key, root.Generation, 2,
			keyed(t, "c", "", []string{"reviewer"}), keyed(t, "m", "", []string{"implementer:k"}), keyed(t, "y", "", []string{"implementer:k", "tester:y"}),
			keyed(t, "e", "", []string{"tester"}, "c"), keyed(t, "z", "", []string{"implementer", "tester:zt"}, "m", "y", "e"))))
		joinFactSpent(t, "the end of the join of d, which version 2 replaced", apply("task-joined:replaced", lateEnd(root)))

		if _, held := tasksOf(t, pool, engine, root.Key)["d"]; held {
			t.Fatalf("the plan of %s after version 2 holds task d, want it replaced", root.Key)
		}
		if starts := roleStartsOf(t, pool, root.Key, claim.RoleTester); len(starts) != 0 {
			t.Fatalf("the tester's starts of %s after the end of the join of a replaced task = %+v, want none: e's step waits for its own join", root.Key, starts)
		}
	})
	t.Run("a later version that changes y and d", func(t *testing.T) {
		t.Parallel()
		pool, engine, root, apply := stoppedWaiters(t)

		mustTake(t, "version 2", apply("version-2", laterVersion(t, root.Key, root.Generation, 2,
			keyed(t, "c", "", []string{"reviewer"}), keyed(t, "m", "", []string{"implementer:k"}), keyed(t, "y", " Again.", []string{"implementer:k", "tester:y"}),
			keyed(t, "d", " Again.", []string{"tester"}, "c"), keyed(t, "z", "", []string{"implementer", "tester:zt"}, "m", "y", "d"))))

		tasks := tasksOf(t, pool, engine, root.Key)
		assertWaits(t, tasks, "y", stepPlace(1), record.StepWaitJoin)
		assertWaits(t, tasks, "d", stepPlace(1), record.StepWaitJoin)
		if rows := joinRowsOf(t, pool, root.Key); !slices.Contains(rows, "y at 1") || !slices.Contains(rows, "d at 1") {
			t.Fatalf("the task_branch rows of %s after version 2 = %v, want one for y and one for d: each starts again and joins its needs", root.Key, rows)
		}
	})
}
