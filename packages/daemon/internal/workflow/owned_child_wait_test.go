package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// The owner migration can leave a plan of several tasks with one provable owner of an existing
// child wait and unrelated tasks still running. No register_plan now reaches that state from a
// running plan of one task. These tests seed the migrated plan through seedTasks, then use the
// stored task identity to seed its owned wait through cwOwnedWait and check its derived standing.

// cwOwnedTask is the task text the seeded wait holds for its owner: the task its held start gives
// the owner's worker, which no other task's text or block names.
const cwOwnedTask = "Continue the owner's held work. Issue: LEGION-208."

// cwOwnedReason is the reason the seeded wait keeps.
const cwOwnedReason = "the owner's own transition held its start, while these Dispatch children of LEGION-208 were open: LEGION-209 (todo)"

// cwOwnedWait seeds key's wait on its open child cwChild, holding the start of start for owner, a
// task of the plan the test wrote standing at that start's place, with the issue's status status,
// and seeds the issue at at, where its tasks then put it (seedAt), and answers the wait as written.
func cwOwnedWait(t *testing.T, pool *pgxpool.Pool, key, owner string, start, at phase.Phase, status string) record.ChildrenWait {
	t.Helper()
	var issue record.Issue
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		read, err := records.Issue(t.Context(), tx, key)
		if err != nil || read == nil {
			return fmt.Errorf("read %s before its wait: %v (recorded %t)", key, err, read != nil)
		}
		id, err := recordtest.TaskOf(t.Context(), tx, records, key, read.Generation, owner)
		if err != nil {
			return err
		}
		issue = *read
		waited := cwAt.Add(-time.Hour)
		issue.Status = status
		issue.SetChildrenWait(&record.ChildrenWait{Owner: id, Start: start, Task: cwOwnedTask, Reason: cwOwnedReason, Since: waited,
			Children: []string{cwChild}})
		return nil
	})
	seedAt(t, pool, issue, at)
	wait := storedIssue(t, pool, key).ChildrenWait
	if wait == nil || wait.Owner.String() != owner || wait.Start != start {
		t.Fatalf("premise: %s holds the wait %+v, want one of task %s holding %s", key, wait, owner, start)
	}
	return *wait
}

// sameOwnedWait says whether a and b are one wait: its owner, its start, its task, its reason and
// its moment.
func sameOwnedWait(a, b *record.ChildrenWait) bool {
	return a != nil && b != nil && a.Owner == b.Owner && a.Start == b.Start && a.Task == b.Task && a.Reason == b.Reason && a.Since.Equal(b.Since)
}

// returnRefused runs ReturnFromChildren on key in a fact's transaction, settled as a fact's
// application settles it (Engine.SettleFact: the starts it hands the workflow core are decided
// there), and answers its error, which the transaction rolls back with everything it wrote.
func returnRefused(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) error {
	t.Helper()
	return store.TransactScoped(engine.OpenFact(t.Context()), testpg.ForProject(pool), "the test's fact", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return fmt.Errorf("read %s: %v", key, err)
		}
		if err := engine.ReturnFromChildren(ctx, tx, *issue); err != nil {
			return err
		}
		return engine.SettleFact(ctx, tx)
	})
}

// The return out of a wait on open children sends its owner, alone, the start the wait holds, on
// the owner's own canonical place, role, claim and task text (ReturnFromChildren, ownerStart).
// The parent runs task a, `implementer:a tester`, at its tester's step 2 on agents impl-a and
// tester-a, and task b, `implementer:b reviewer`, the owner, stands at its step 1, where the wait
// holds its start of implementing before b ever ran: owner-before-run. c needs both. a sorts
// before b, as scopesOn reads them. While the child is open b starts nothing, a's tester works on,
// and the parent stands in testing, where a's work puts it. Once the child is done, b's implementer
// starts once, at b's step 1, on b's claim impl-b, with the task the wait holds, and a is given no
// start.
//
// The faults it catches: a return that reads the first task's place, its role or claim, or its
// text in place of the owner's, and an owner a stored run or a made-up run must name before its
// first run.
func TestEachTaskOfAParentGetsTheStartItsChildrenHeld(t *testing.T) {
	t.Parallel()
	t.Run("owner-before-run", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Testing)
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"implementer:a", "tester"}, agents: []claim.Agent{"impl-a", "tester-a"}, state: record.TaskRunning, place: stepPlace(2)},
			planTask{id: "b", steps: []string{"implementer:b", "reviewer"}, agents: []claim.Agent{"impl-b", "reviewer-b"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"tester-c"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
		seedTaskPRs(t, pool, root.Key, "a", "b")
		mirrorChild(t, pool, cwChild, root.Key, "todo", 1)
		wait := cwOwnedWait(t, pool, root.Key, "b", phase.Implementing, phase.Testing, "testing")
		testers := len(startsOfTask(t, pool, root.Key, claim.RoleTester, "a"))

		onTask(t, pool, engine, root.Key, "b", func(_ context.Context, _ pgx.Tx, s TaskScope) error {
			if s.run != (record.StepRef{}) || s.issue.ChildrenWait == nil || s.issue.ChildrenWait.Owner != s.taskID || s.at() != phase.AwaitingChildren {
				t.Errorf("task b before its first run = run %+v, wait %+v, standing %s; want no run, the wait naming b's own identity, and awaiting_children",
					s.run, s.issue.ChildrenWait, s.at())
			}
			return nil
		})
		onTask(t, pool, engine, root.Key, "a", func(_ context.Context, _ pgx.Tx, s TaskScope) error {
			if s.at() != phase.Testing {
				t.Fatalf("task a stands in %s while b waits, want testing, its own step", s.at())
			}
			return nil
		})
		if starts := startsOfTask(t, pool, root.Key, claim.RoleImplementer, "b"); len(starts) != 0 {
			t.Fatalf("b's implementer's starts while the child is open = %+v, want none", starts)
		}

		mirrorChild(t, pool, cwChild, root.Key, "done", 2)
		if err := returnRefused(t, pool, engine, root.Key); err != nil {
			t.Errorf("the return of %s refused task b's own held start before b's first run: %v; want it released", root.Key, err)
		}

		starts := startsOfTask(t, pool, root.Key, claim.RoleImplementer, "b")
		if len(starts) != 1 {
			t.Errorf("b's implementer's starts after the return = %+v, want one", starts)
		} else if start := starts[0]; start.Phase != phase.Implementing || startClaim(t, root.Key, start) != agentClaim(t, root.Key, "impl-b") ||
			!strings.HasPrefix(start.Task, wait.Task) || strings.Contains(start.Task, "Do a.") {
			t.Errorf("the return's start = %+v (claim %s), want implementing on b's claim impl-b with the task the wait held, %q, and nothing of a's",
				start, startClaim(t, root.Key, start), wait.Task)
		}
		if others := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(others) != 1 {
			t.Errorf("the implementer's starts after the return = %+v, want b's alone", others)
		}
		if got := len(startsOfTask(t, pool, root.Key, claim.RoleTester, "a")); got != testers {
			t.Errorf("a's tester's starts after the return = %d, want the %d it had: a held no start", got, testers)
		}
		tasks := tasksOf(t, pool, engine, root.Key)
		assertRuns(t, tasks, "b", stepPlace(1))
		assertRuns(t, tasks, "a", stepPlace(2))
		if back := issueOf(t, pool, engine, root.Key); back.Phase != phase.Implementing || back.ChildrenWait != nil {
			t.Errorf("%s after the return stands in %s holding %+v, want implementing, b's step, holding nothing", root.Key, back.Phase, back.ChildrenWait)
		}
	})
}

// ownerAndSibling seeds a parent running task a, `implementer:a`, at its step 1 on agent impl-a,
// task b, `implementer:b`, the owner of the wait on its open child, at its step 1 on agent impl-b,
// holding its start of implementing, the very phase a works at, and c, which needs both: an
// unrelated task at the same phase as the wait's start, on a distinct agent. The parent stands in
// implementing, where a's work puts it.
func ownerAndSibling(t *testing.T, pool *pgxpool.Pool) (record.Issue, record.ChildrenWait) {
	t.Helper()
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"tester-c"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	seedTaskPRs(t, pool, root.Key, "a", "b")
	mirrorChild(t, pool, cwChild, root.Key, "todo", 1)
	return root, cwOwnedWait(t, pool, root.Key, "b", phase.Implementing, phase.Implementing, "in_progress")
}

// The return out of awaiting_children starts no task but the wait's owner: a's implementer, at
// work at the same phase as the start the wait holds, is given no start beyond the ones it had,
// and b's implementer starts once (ReturnFromChildren, ownerStart). Its subcases:
//
//   - owner-disposition-and-reuse: a later version that removes the running owner is refused
//     (plan.RunningChange) and changes nothing; the architect's stop_task of the owner while a runs
//     ends the wait in the stop's transaction and starts nothing in its place; and a later version
//     that gives task b again, by the same name, starts b at its first step as any changed stopped
//     task starts, while the child is still open, holding no wait, so the return starts nothing
//     more: a removed owner's wait reaches neither another task nor a same-name task.
//   - missing-owner: the owner's row is gone from the plan, which no write of the daemon does: the
//     return refuses, naming the issue and the owner, writes nothing, and starts nobody, neither the
//     owner nor the task a fallback would choose.
//
// The fault the main case catches is a return that starts every running task at the wait's phase:
// a's implementer starts again.
func TestTheReturnFromChildrenStartsNoTaskThatHoldsNoStart(t *testing.T) {
	t.Parallel()
	t.Run("the owner alone", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root, _ := ownerAndSibling(t, pool)
		before := len(startsOfTask(t, pool, root.Key, claim.RoleImplementer, "a"))
		onTask(t, pool, engine, root.Key, "a", func(_ context.Context, _ pgx.Tx, s TaskScope) error {
			if s.at() != phase.Implementing || record.StartHeldByChildren(s.issue, s.plan, "a", phase.Implementing) {
				t.Fatalf("task a, at the wait's phase on its own agent, stands in %s, held %t; want implementing, not held",
					s.at(), record.StartHeldByChildren(s.issue, s.plan, "a", phase.Implementing))
			}
			return nil
		})

		returnsFromChildren(t, pool, engine, root.Key)

		if after := len(startsOfTask(t, pool, root.Key, claim.RoleImplementer, "a")); after != before {
			t.Fatalf("the starts of a's implementer after the return = %d, want the %d it had: a held no start, and its implementer works on", after, before)
		}
		starts := startsOfTask(t, pool, root.Key, claim.RoleImplementer, "b")
		if len(starts) != 1 || startClaim(t, root.Key, starts[0]) != agentClaim(t, root.Key, "impl-b") || !strings.HasPrefix(starts[0].Task, cwOwnedTask) {
			t.Fatalf("b's implementer's starts after the return = %+v, want one, on b's claim impl-b with the held task", starts)
		}
		if back := issueOf(t, pool, engine, root.Key); back.Phase != phase.Implementing || back.ChildrenWait != nil {
			t.Fatalf("%s after the return stands in %s holding %+v, want implementing holding nothing", root.Key, back.Phase, back.ChildrenWait)
		}
	})
	t.Run("owner-disposition-and-reuse", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root, wait := ownerAndSibling(t, pool)
		apply := applyFacts(t, pool, engine)
		before := len(startsOfTask(t, pool, root.Key, claim.RoleImplementer, "a"))

		refused := apply("version-2-refused", laterVersion(t, root.Key, root.Generation, 2,
			keyed(t, "a", "", []string{"implementer:a"}), keyed(t, "c", "", []string{"tester"}, "a")))
		if refused.Refusal == nil {
			t.Fatalf("a later version that removes the running owner b was taken: %+v, want it refused", refused)
		}
		if got := storedIssue(t, pool, root.Key); !sameOwnedWait(got.ChildrenWait, &wait) {
			t.Fatalf("%s after the refused version holds %+v, want the wait as it stood, %+v", root.Key, got.ChildrenWait, wait)
		}

		if result := apply("stop-b", ownersStop(t, root, "b")); result.Refusal != nil {
			t.Fatalf("the owner's stop of b while a runs was refused: %+v", result.Refusal)
		}
		stopped := issueOf(t, pool, engine, root.Key)
		if stopped.ChildrenWait != nil || stopped.Phase != phase.Implementing {
			t.Errorf("%s after the stop of b stands in %s holding %+v, want implementing, a's, with no wait", root.Key, stopped.Phase, stopped.ChildrenWait)
		}
		if b := tasksOf(t, pool, engine, root.Key)["b"]; b.State != record.TaskStopped {
			t.Fatalf("task b after its owner's stop is %s, want stopped", b.State)
		}
		if starts := startsOfTask(t, pool, root.Key, claim.RoleImplementer, "b"); len(starts) != 0 {
			t.Fatalf("b's starts after its stop = %+v, want none: the disposal starts nothing in its place", starts)
		}
		if after := len(startsOfTask(t, pool, root.Key, claim.RoleImplementer, "a")); after != before {
			t.Fatalf("a's implementer's starts after b's stop = %d, want the %d it had", after, before)
		}

		mustTake(t, "version 2", apply("version-2", laterVersion(t, root.Key, root.Generation, 2,
			keyed(t, "a", "", []string{"implementer:a"}), keyed(t, "b", " Again.", []string{"implementer:b"}),
			keyed(t, "c", "", []string{"tester"}, "a", "b"))))

		reused := issueOf(t, pool, engine, root.Key)
		if reused.ChildrenWait != nil {
			t.Errorf("%s after a later task of b's name holds %+v, want no wait: the reuse inherits none", root.Key, reused.ChildrenWait)
		}
		onTask(t, pool, engine, root.Key, "b", func(_ context.Context, _ pgx.Tx, s TaskScope) error {
			if s.at() == phase.AwaitingChildren {
				t.Error("the later task b stands in awaiting_children, want it to inherit no wait")
			}
			return nil
		})
		starts := startsOfTask(t, pool, root.Key, claim.RoleImplementer, "b")
		if len(starts) != 1 || strings.HasPrefix(starts[0].Task, cwOwnedTask) {
			t.Errorf("the later b's starts while the child is open = %+v, want its own one start, with nothing of the old wait's task", starts)
		}

		returnsFromChildren(t, pool, engine, root.Key)

		if got := len(startsOfTask(t, pool, root.Key, claim.RoleImplementer, "b")); got != 1 {
			t.Errorf("b's starts after the return = %d, want the one it had: no wait stood, and no start is sent again", got)
		}
		if after := len(startsOfTask(t, pool, root.Key, claim.RoleImplementer, "a")); after != before {
			t.Fatalf("a's implementer's starts after the return = %d, want the %d it had", after, before)
		}
	})
	t.Run("missing-owner", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root, wait := ownerAndSibling(t, pool)
		before := len(startsOfTask(t, pool, root.Key, claim.RoleImplementer, "a"))
		seedRecord(t, pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(t.Context(), `delete from plan_tasks where issue = $1 and generation = $2 and task = 'b'`, root.Key, int64(root.Generation))
			return err
		})
		mirrorChild(t, pool, cwChild, root.Key, "done", 2)
		outbox := outboxRowsOf(t, pool, root.Key)

		err := returnRefused(t, pool, engine, root.Key)

		if err == nil || !strings.Contains(err.Error(), root.Key) || !strings.Contains(err.Error(), "task b") {
			t.Errorf("the return of %s whose owner's row is gone = %v, want a refusal naming the issue and task b", root.Key, err)
		}
		if got := storedIssue(t, pool, root.Key); !sameOwnedWait(got.ChildrenWait, &wait) {
			t.Errorf("%s after the refused return holds %+v, want the wait unchanged: %+v", root.Key, got.ChildrenWait, wait)
		}
		if got := outboxRowsOf(t, pool, root.Key); got != outbox {
			t.Errorf("the refused return wrote %d outbox rows, want none", got-outbox)
		}
		if after := len(startsOfTask(t, pool, root.Key, claim.RoleImplementer, "a")); after != before {
			t.Fatalf("a's implementer's starts after the refused return = %d, want the %d it had: no other task takes the start", after, before)
		}
	})
}

// The return out of awaiting_children writes Dispatch the status of where the parent's tasks put
// it once the owner is back, once (ReturnFromChildren over tasksStanding), and never the status of
// the phase the owner goes back to where another task puts the parent elsewhere. Task b, the
// owner, holds its start of reviewing at its reviewer's step 2:
//
//   - a waits for b: the parent stands in awaiting_children, showing in_progress, and the return
//     puts it in reviewing, b's phase: one status write, needs_review;
//   - a runs at its tester's step: the parent stands in testing, where a's work puts it, showing
//     testing, and stays there after the return: no status write.
//
// The fault it catches is a return that writes the status of the owner's phase and then the status
// of the phase its tasks put the parent in: the second case writes two.
func TestTheReturnFromChildrenWritesTheStatusOfWhereItsTasksStandOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		a             planTask
		before, after phase.Phase
		status        string
		writes        []string
	}{
		{name: "no other task runs", before: phase.AwaitingChildren, after: phase.Reviewing, status: "in_progress", writes: []string{PhaseStatus(phase.Reviewing)},
			a: planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, needs: []string{"b"}, state: record.TaskWaiting}},
		{name: "a runs at its tester's step", before: phase.Testing, after: phase.Testing, status: "testing", writes: []string{},
			a: planTask{id: "a", steps: []string{"implementer:a", "tester"}, agents: []claim.Agent{"impl-a", "tester-a"}, state: record.TaskRunning, place: stepPlace(2)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, tc.before)
			seedTasks(t, pool, root.Key, root.Generation, tc.a,
				planTask{id: "b", steps: []string{"implementer:b", "reviewer"}, agents: []claim.Agent{"impl-b", "reviewer-b"}, state: record.TaskRunning, place: stepPlace(2)},
				planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"tester-c"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
			seedTaskPRs(t, pool, root.Key, "b")
			mirrorChild(t, pool, cwChild, root.Key, "todo", 1)
			cwOwnedWait(t, pool, root.Key, "b", phase.Reviewing, tc.before, tc.status)
			before := queuedStatuses(t, pool)

			returnsFromChildren(t, pool, engine, root.Key)

			if writes := queuedStatuses(t, pool)[len(before):]; !slices.Equal(writes, tc.writes) {
				t.Fatalf("the status writes the return queued for %s = %q, want %q: the status of %s, where its tasks put it, once and alone",
					root.Key, writes, tc.writes, tc.after)
			}
			back := issueOf(t, pool, engine, root.Key)
			if back.Phase != tc.after || back.ChildrenWait != nil {
				t.Fatalf("%s after the return stands in %s holding %+v, want %s holding nothing", root.Key, back.Phase, back.ChildrenWait, tc.after)
			}
		})
	}
}

// A parent whose wait holds the start of one task stands where its other tasks' work puts it, and
// keeps the wait whole (derivedStanding). The wait's owner b holds its start of reviewing at its
// reviewer's step, and a, which needs nothing, waits at no act: the parent stands in
// awaiting_children. A later version that changes a's text starts a at its first step, which no
// open child holds, since the plan holds several tasks: a's implementer starts, the parent stands
// in implementing, earlier than b's reviewing, and the wait keeps its owner, start, task, reason and
// moment, and b's reviewer starts nothing while the child is open. Once the child is done, b's
// reviewer starts once, a's implementer is not started again, and the parent stays in implementing,
// so the return queues no status.
//
// The unrelated-work-finishes-before-return case takes a through its implementation and tester's
// pass, using a's own open pull request. b's wait stays whole and its reviewer starts nothing
// while the child is open. With a done and c still waiting, the parent is back in awaiting_children,
// showing in_progress. The return starts b's reviewer once on b's own reviewing step, leaves a
// done and c waiting, and puts the parent in reviewing: one status write, needs_review.
//
// The faults it catches: a wait cleared or rewritten when unrelated work changes the issue's
// phase, a held start of b sent or a's start held, and the compound fault where the return also
// reads a's place instead of b's, which fails b's release here rather than a check of the issues table.
func TestAParentOfTwoTasksAtTwoPhasesWaitsHoldingTheStartOfOne(t *testing.T) {
	t.Parallel()
	t.Run("unrelated work stays implementing", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Reviewing)
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"implementer:a", "tester"}, agents: []claim.Agent{"impl-a", "tester-a"}, state: record.TaskWaiting},
			planTask{id: "b", steps: []string{"implementer:b", "reviewer"}, agents: []claim.Agent{"impl-b", "reviewer-b"}, state: record.TaskRunning, place: stepPlace(2)},
			planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"tester-c"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
		seedTaskPRs(t, pool, root.Key, "b")
		mirrorChild(t, pool, cwChild, root.Key, "todo", 1)
		wait := cwOwnedWait(t, pool, root.Key, "b", phase.Reviewing, phase.AwaitingChildren, "in_progress")

		mustTake(t, "version 2", applyFacts(t, pool, engine)("version-2", laterVersion(t, root.Key, root.Generation, 2,
			keyed(t, "a", " Start now.", []string{"implementer:a", "tester"}), keyed(t, "b", "", []string{"implementer:b", "reviewer"}),
			keyed(t, "c", "", []string{"tester"}, "a", "b"))))

		advanced := issueOf(t, pool, engine, root.Key)
		if advanced.Phase != phase.Implementing || !sameOwnedWait(advanced.ChildrenWait, &wait) {
			t.Fatalf("%s after a's start stands in %s holding %+v, want implementing, a's, with the wait unchanged: %+v", root.Key, advanced.Phase, advanced.ChildrenWait, wait)
		}
		if starts := startsOfTask(t, pool, root.Key, claim.RoleImplementer, "a"); len(starts) != 1 {
			t.Fatalf("a's implementer's starts while the child is open = %+v, want one: no open child holds a task of a plan of several", starts)
		}
		if starts := roleStartsOf(t, pool, root.Key, claim.RoleReviewer); len(starts) != 0 {
			t.Fatalf("the reviewer's starts while the child is open = %+v, want none: b's start waits", starts)
		}
		statuses := len(queuedStatuses(t, pool))

		returnsFromChildren(t, pool, engine, root.Key)

		starts := startsOfTask(t, pool, root.Key, claim.RoleReviewer, "b")
		if len(starts) != 1 || startClaim(t, root.Key, starts[0]) != agentClaim(t, root.Key, "reviewer-b") || starts[0].Phase != phase.Reviewing {
			t.Fatalf("b's reviewer's starts after the return = %+v, want one of reviewing, on b's reviewer-b", starts)
		}
		if got := startsOfTask(t, pool, root.Key, claim.RoleImplementer, "a"); len(got) != 1 {
			t.Fatalf("a's implementer's starts after the return = %+v, want the one it had", got)
		}
		tasks := tasksOf(t, pool, engine, root.Key)
		assertRuns(t, tasks, "a", stepPlace(1))
		assertRuns(t, tasks, "b", stepPlace(2))
		if back := issueOf(t, pool, engine, root.Key); back.Phase != phase.Implementing || back.ChildrenWait != nil {
			t.Fatalf("%s after the return stands in %s holding %+v, want implementing holding nothing", root.Key, back.Phase, back.ChildrenWait)
		}
		if got := queuedStatuses(t, pool)[statuses:]; len(got) != 0 {
			t.Fatalf("the return queued the status writes %q, want none: implementing shows the status it shows", got)
		}
	})
	t.Run("unrelated work finishes before return", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Reviewing)
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"implementer:a", "tester"}, agents: []claim.Agent{"impl-a", "tester-a"}, state: record.TaskWaiting},
			planTask{id: "b", steps: []string{"implementer:b", "reviewer"}, agents: []claim.Agent{"impl-b", "reviewer-b"}, state: record.TaskRunning, place: stepPlace(2)},
			planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"tester-c"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
		seedTaskPRs(t, pool, root.Key, "a", "b")
		mirrorChild(t, pool, cwChild, root.Key, "todo", 1)
		wait := cwOwnedWait(t, pool, root.Key, "b", phase.Reviewing, phase.AwaitingChildren, "in_progress")

		mustTake(t, "version 2", applyFacts(t, pool, engine)("version-2", laterVersion(t, root.Key, root.Generation, 2,
			keyed(t, "a", " Start now.", []string{"implementer:a", "tester"}), keyed(t, "b", "", []string{"implementer:b", "reviewer"}),
			keyed(t, "c", "", []string{"tester"}, "a", "b"))))

		advanced := issueOf(t, pool, engine, root.Key)
		if advanced.Phase != phase.Implementing || !sameOwnedWait(advanced.ChildrenWait, &wait) {
			t.Fatalf("%s after a's start stands in %s holding %+v, want implementing, a's, with the wait unchanged: %+v", root.Key, advanced.Phase, advanced.ChildrenWait, wait)
		}
		if starts := startsOfTask(t, pool, root.Key, claim.RoleImplementer, "a"); len(starts) != 1 {
			t.Fatalf("a's implementer's starts while the child is open = %+v, want one: no open child holds a task of a plan of several", starts)
		}
		if starts := startsOfTask(t, pool, root.Key, claim.RoleReviewer, "b"); len(starts) != 0 {
			t.Fatalf("b's reviewer's starts while the child is open = %+v, want none: b's start waits", starts)
		}

		taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")

		assertRuns(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(2))
		inTesting := issueOf(t, pool, engine, root.Key)
		if inTesting.Phase != phase.Testing || !sameOwnedWait(inTesting.ChildrenWait, &wait) {
			t.Fatalf("%s after a's implementation stands in %s holding %+v, want testing, a's, with the wait unchanged: %+v", root.Key, inTesting.Phase, inTesting.ChildrenWait, wait)
		}
		if starts := startsOfTask(t, pool, root.Key, claim.RoleTester, "a"); len(starts) != 1 || starts[0].Phase != phase.Testing {
			t.Fatalf("a's tester's starts while the child is open = %+v, want one of testing", starts)
		}
		if starts := startsOfTask(t, pool, root.Key, claim.RoleReviewer, "b"); len(starts) != 0 {
			t.Fatalf("b's reviewer's starts after a's implementation = %+v, want none: the child is still open", starts)
		}

		taskMoves(t, pool, engine, root.Key, "a", TriggerTesterPassed, "")

		tasks := tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "a", record.TaskDone, stepPlace(2))
		assertTask(t, tasks, "c", record.TaskWaiting, record.TaskPlace{})
		waiting := issueOf(t, pool, engine, root.Key)
		if waiting.Phase != phase.AwaitingChildren || waiting.Status != "in_progress" || !sameOwnedWait(waiting.ChildrenWait, &wait) {
			t.Fatalf("%s after a's tester passed stands in %s showing %s holding %+v, want awaiting_children showing in_progress with the wait unchanged: %+v",
				root.Key, waiting.Phase, waiting.Status, waiting.ChildrenWait, wait)
		}
		if starts := startsOfTask(t, pool, root.Key, claim.RoleReviewer, "b"); len(starts) != 0 {
			t.Fatalf("b's reviewer's starts after a's tester passed = %+v, want none: the child is still open", starts)
		}
		// a is done: the return starts none of its steps again, so its starts stay as a's last move
		// left them.
		implementerStarts := startsOfTask(t, pool, root.Key, claim.RoleImplementer, "a")
		testerStarts := startsOfTask(t, pool, root.Key, claim.RoleTester, "a")
		statuses := len(queuedStatuses(t, pool))

		returnsFromChildren(t, pool, engine, root.Key)

		starts := startsOfTask(t, pool, root.Key, claim.RoleReviewer, "b")
		if len(starts) != 1 || startClaim(t, root.Key, starts[0]) != agentClaim(t, root.Key, "reviewer-b") || starts[0].Phase != phase.Reviewing {
			t.Fatalf("b's reviewer's starts after the return = %+v, want one of reviewing, on b's reviewer-b", starts)
		}
		if got := startsOfTask(t, pool, root.Key, claim.RoleImplementer, "a"); len(got) != len(implementerStarts) {
			t.Fatalf("a's implementer's starts after the return = %+v, want the %d it had once done: %+v", got, len(implementerStarts), implementerStarts)
		}
		if got := startsOfTask(t, pool, root.Key, claim.RoleTester, "a"); len(got) != len(testerStarts) {
			t.Fatalf("a's tester's starts after the return = %+v, want the %d it had once done: %+v", got, len(testerStarts), testerStarts)
		}
		tasks = tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "a", record.TaskDone, stepPlace(2))
		assertRuns(t, tasks, "b", stepPlace(2))
		assertTask(t, tasks, "c", record.TaskWaiting, record.TaskPlace{})
		if back := issueOf(t, pool, engine, root.Key); back.Phase != phase.Reviewing || back.Status != PhaseStatus(phase.Reviewing) || back.ChildrenWait != nil {
			t.Fatalf("%s after the return stands in %s showing %s holding %+v, want reviewing showing needs_review holding nothing", root.Key, back.Phase, back.Status, back.ChildrenWait)
		}
		if got := queuedStatuses(t, pool)[statuses:]; !slices.Equal(got, []string{PhaseStatus(phase.Reviewing)}) {
			t.Fatalf("the return queued the status writes %q, want needs_review once: only b's reviewer runs", got)
		}
	})
}

// ownedStandings seeds key's plan rows of tasks and answers its plan and the stored identity of
// each task, by id.
func ownedStandings(t *testing.T, pool *pgxpool.Pool, key string, tasks ...planTask) *record.StoredPlan {
	t.Helper()
	stepRootOf(t, pool, key, phase.Implementing)
	seedTasks(t, pool, key, 1, tasks...)
	var stored *record.StoredPlan
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		stored, err = record.NewStore().Plan(t.Context(), tx, key, 1)
		return err
	})
	return stored
}

// ownedIssue is key at generation 1 holding a wait on its children of task owner of stored at
// start.
func ownedIssue(t *testing.T, key string, stored *record.StoredPlan, owner string, start phase.Phase) record.Issue {
	t.Helper()
	row, ok := stored.TaskOf(owner)
	if !ok {
		t.Fatalf("the plan of %s holds no task %s", key, owner)
	}
	return record.Issue{Key: key, Generation: 1, Phase: phase.AwaitingChildren,
		ChildrenWait: &record.ChildrenWait{Owner: row.ID, Start: start, Task: "Review b.", Reason: cwOwnedReason, Since: cwAt, Children: []string{cwChild}}}
}

// The wait holds its owner's task alone: each other running task stands where its own row puts it,
// at the wait's phase on another agent too, and the issue stands where those tasks' work puts it,
// in awaiting_children only once none of them runs (TaskScope.standing, derivedStanding). Task z,
// needing a and b and not started, is the plan's one task that no task needs, as intake requires
// (record.HoldPlanSinks); it stands at admitted.
//
// The fault it catches is a wait projected onto every task at its start's phase:
// the unrelated reviewer a stands in awaiting_children.
func TestEachTaskOfAWaitingParentStandsAtTheStartItHolds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		a    planTask
		want map[string]phase.Phase
	}{
		{name: "an unrelated task at the wait's phase on another agent",
			a:    planTask{id: "a", steps: []string{"implementer:a", "reviewer"}, agents: []claim.Agent{"impl-a", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)},
			want: map[string]phase.Phase{"a": phase.Reviewing, "b": phase.AwaitingChildren, "z": phase.Admitted, "": phase.Reviewing}},
		{name: "an unrelated task at another phase",
			a:    planTask{id: "a", steps: []string{"implementer:a", "reviewer"}, agents: []claim.Agent{"impl-a", "reviewer"}, state: record.TaskRunning, place: stepPlace(1)},
			want: map[string]phase.Phase{"a": phase.Implementing, "b": phase.AwaitingChildren, "z": phase.Admitted, "": phase.Implementing}},
		{name: "no other task runs",
			a:    planTask{id: "a", steps: []string{"implementer:a", "reviewer"}, agents: []claim.Agent{"impl-a", "reviewer"}, needs: []string{"b"}, state: record.TaskWaiting},
			want: map[string]phase.Phase{"a": phase.Admitted, "b": phase.AwaitingChildren, "z": phase.Admitted, "": phase.AwaitingChildren}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			stored := ownedStandings(t, pool, cwParent, tc.a,
				planTask{id: "b", steps: []string{"implementer:b", "reviewer"}, agents: []claim.Agent{"impl-b", "reviewer-2"}, state: record.TaskRunning, place: stepPlace(2)},
				sinkOf("a", "b"))
			issue := ownedIssue(t, cwParent, stored, "b", phase.Reviewing)
			for _, s := range scopesOn(issue, stored) {
				if s.at() != tc.want[s.Task()] {
					t.Errorf("task %s of %s stands in %s, want %s", s.Task(), cwParent, s.at(), tc.want[s.Task()])
				}
			}
			if got, hold := derivedStanding(issue, walksOf(cwParent, stored)); got != tc.want[""] || hold != nil {
				t.Errorf("%s stands in %s (hold %+v), want %s", cwParent, got, hold, tc.want[""])
			}
		})
	}
}

// The standing of a parent whose wait holds its owner's start is where its other running tasks'
// work puts it, and awaiting_children where none runs; a wait whose owner stands elsewhere than its
// start stands no task in it (derivedStanding). It is a pure table of the derived phase: it reads
// no write of the wait. The plan of several tasks ends with z, needing a and b and not started, its
// one task that no task needs, as intake requires (record.HoldPlanSinks).
func TestAWaitOnChildrenStandsOverTheStartOfAnyRunningTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	a := planTask{id: "a", steps: []string{"implementer:a", "reviewer"}, agents: []claim.Agent{"impl-a", "reviewer"}, state: record.TaskRunning, place: stepPlace(1)}
	b := planTask{id: "b", steps: []string{"implementer:b", "reviewer"}, agents: []claim.Agent{"impl-b", "reviewer-2"}, state: record.TaskRunning, place: stepPlace(2)}
	several := ownedStandings(t, pool, cwParent, a, b, sinkOf("a", "b"))
	one := ownedStandings(t, pool, "LEGION-210",
		planTask{id: "a", steps: []string{"implementer:a", "reviewer"}, agents: []claim.Agent{"impl-a", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)})
	held := ownedStandings(t, pool, "LEGION-211",
		planTask{id: "a", steps: []string{"implementer:a", "reviewer"}, agents: []claim.Agent{"impl-a", "reviewer"}, state: record.TaskHeld, place: stepPlace(2)})
	for _, tc := range []struct {
		name   string
		key    string
		stored *record.StoredPlan
		owner  string
		start  phase.Phase
		want   phase.Phase
	}{
		{name: "the owner waits at the later phase, another task runs", key: cwParent, stored: several, owner: "b", start: phase.Reviewing, want: phase.Implementing},
		{name: "the owner waits at the earlier phase, another task runs", key: cwParent, stored: several, owner: "a", start: phase.Implementing, want: phase.Reviewing},
		{name: "the owner stands at no start of the wait", key: cwParent, stored: several, owner: "b", start: phase.Testing, want: phase.Implementing},
		{name: "one task, the owner at its start", key: "LEGION-210", stored: one, owner: "a", start: phase.Reviewing, want: phase.AwaitingChildren},
		{name: "one task, the owner at another phase", key: "LEGION-210", stored: one, owner: "a", start: phase.Implementing, want: phase.Reviewing},
		{name: "one held task", key: "LEGION-211", stored: held, owner: "a", start: phase.Reviewing, want: phase.Held},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			issue := ownedIssue(t, tc.key, tc.stored, tc.owner, tc.start)
			got, hold := derivedStanding(issue, walksOf(tc.key, tc.stored))
			if got != tc.want || (hold != nil) != (tc.want == phase.Held) {
				t.Fatalf("a wait of %s holding %s stands in %s (hold %+v), want %s", tc.owner, tc.start, got, hold, tc.want)
			}
		})
	}
}

// sinkOf is task z, `implementer:z`, waiting and needing needs: the one task that no task needs of a
// plan whose other tasks it needs, as intake requires (record.HoldPlanSinks).
func sinkOf(needs ...string) planTask {
	return planTask{id: "z", steps: []string{"implementer:z"}, agents: []claim.Agent{"impl-z"}, needs: needs, state: record.TaskWaiting}
}

// A task that comes due while its parent's owner waits on an open Dispatch child inherits nothing
// of the wait: a plan of several tasks has its starts held by no unbound child
// (unboundChildrenHold), so the task starts while the child is open and stands where its own row
// puts it. The return starts the owner alone and does not repeat the unrelated start. The wait's
// owner a, `implementer:a reviewer`, holds its start of reviewing at its
// step 2, and z, which needs it, waits. Then:
//
//   - a later version adds f, `implementer:f tester:check-f`, which needs nothing;
//   - a later version adds f, `implementer:f reviewer:review-f`, which reaches reviewing
//     while the owner's review start is still held;
//   - c, which runs at its one step and does not merge, passes it, and d, which needs c, comes due.
//
// And where no wait stands at all, an open child still binds no task of a plan of two: c,
// `implementer:c`, which does not merge, passes its one step, and d, `implementer:d`, which needs c,
// comes due and starts once while the child is open, and the issue holds no wait.
//
// The fault it catches is a blanket gate of an unbound child over a plan of several tasks:
// the new task stands at its first step and starts nothing while the child is open.
func TestTheFirstStepOfAnUnrelatedTaskDoesNotInheritAParentsChildWait(t *testing.T) {
	t.Parallel()
	a := planTask{id: "a", steps: []string{"implementer:a", "reviewer"}, agents: []claim.Agent{"impl-a", "reviewer"},
		state: record.TaskRunning, place: stepPlace(2)}
	z := planTask{id: "z", steps: []string{"implementer:z", "tester:check-z"},
		agents: []claim.Agent{"impl-z", "test-z"}, needs: []string{"a"}, state: record.TaskWaiting}
	for _, tc := range []struct {
		name  string
		tasks []planTask
		pulls []string
		task  string
		role  claim.Role
		at    phase.Phase
		stand phase.Phase
		due   func(t *testing.T, pool *pgxpool.Pool, engine *Engine, root record.Issue)
	}{
		{name: "a later version adds a task that needs nothing", task: "f", role: claim.RoleImplementer, at: phase.AwaitingChildren, stand: phase.Implementing,
			tasks: []planTask{a, z},
			due: func(t *testing.T, pool *pgxpool.Pool, engine *Engine, root record.Issue) {
				mustTake(t, "version 2", applyFacts(t, pool, engine)("version-2", laterVersion(t, root.Key, root.Generation, 2,
					keyed(t, "a", "", a.steps), keyed(t, "f", "", []string{"implementer:f", "tester:check-f"}),
					keyed(t, "z", "", z.steps, "a", "f"))))
			}},
		{name: "an added task reaches the wait's exact review phase", task: "f", role: claim.RoleReviewer, at: phase.AwaitingChildren, stand: phase.Reviewing,
			tasks: []planTask{a, z},
			due: func(t *testing.T, pool *pgxpool.Pool, engine *Engine, root record.Issue) {
				mustTake(t, "version 2", applyFacts(t, pool, engine)("version-2", laterVersion(t, root.Key, root.Generation, 2,
					keyed(t, "a", "", a.steps), keyed(t, "f", "", []string{"implementer:f", "reviewer:review-f"}),
					keyed(t, "z", "", z.steps, "a", "f"))))
				if starts := startsOfTask(t, pool, root.Key, claim.RoleImplementer, "f"); len(starts) != 1 || starts[0].Phase != phase.Implementing {
					t.Fatalf("f's implementer starts = %+v, want one implementing start before its review", starts)
				}
				seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: root.Repo,
					Number: 45, Branch: claim.TaskBranch(root.Key, "f"), Base: root.DefaultBranch, HeadSHA: "head-f", Failing: []string{}})
				taskMoves(t, pool, engine, root.Key, "f", TriggerImplementationReady, "")
			}},
		{name: "a running task that does not merge passes its last step", task: "d", role: claim.RoleImplementer, pulls: []string{"c"},
			at: phase.Implementing, stand: phase.Implementing,
			tasks: []planTask{a,
				{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"impl-c"}, state: record.TaskRunning, place: stepPlace(1)},
				{id: "d", steps: []string{"implementer:d"}, agents: []claim.Agent{"impl-d"}, needs: []string{"c"}, state: record.TaskWaiting},
				{id: "z", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"a", "d"}, state: record.TaskWaiting}},
			due: func(t *testing.T, pool *pgxpool.Pool, engine *Engine, root record.Issue) {
				taskMoves(t, pool, engine, root.Key, "c", TriggerImplementationReady, "")
				if done := tasksOf(t, pool, engine, root.Key)["c"]; done.State != record.TaskDone {
					t.Fatalf("task c after its implementation is %s, want done: it does not merge, and its one step passed", done.State)
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Reviewing)
			seedTasks(t, pool, root.Key, root.Generation, tc.tasks...)
			seedTaskPRs(t, pool, root.Key, append([]string{"a"}, tc.pulls...)...)
			mirrorChild(t, pool, cwChild, root.Key, "todo", 1)
			wait := cwOwnedWait(t, pool, root.Key, "a", phase.Reviewing, tc.at, "in_progress")

			tc.due(t, pool, engine, root)

			starts := startsOfTask(t, pool, root.Key, tc.role, tc.task)
			if len(starts) != 1 || starts[0].Phase != tc.stand {
				t.Fatalf("the %s's starts of task %s while the child is open = %+v, want one of %s: no unbound child holds it", tc.role, tc.task, starts, tc.stand)
			}
			onTask(t, pool, engine, root.Key, tc.task, func(_ context.Context, _ pgx.Tx, s TaskScope) error {
				if s.at() == phase.AwaitingChildren || record.StartHeldByChildren(s.issue, s.plan, tc.task, s.walk.placePhase()) {
					t.Fatalf("task %s stands in %s under the wait %+v, want its own standing: it inherits nothing", tc.task, s.at(), s.issue.ChildrenWait)
				}
				return nil
			})
			if got := storedIssue(t, pool, root.Key); !sameOwnedWait(got.ChildrenWait, &wait) {
				t.Fatalf("%s while the child is open holds %+v, want a's wait unchanged: %+v", root.Key, got.ChildrenWait, wait)
			}
			if reviews := startsOfTask(t, pool, root.Key, claim.RoleReviewer, "a"); len(reviews) != 0 {
				t.Fatalf("a's reviewer's starts while the child is open = %+v, want none", reviews)
			}

			returnsFromChildren(t, pool, engine, root.Key)

			if again := startsOfTask(t, pool, root.Key, tc.role, tc.task); len(again) != 1 {
				t.Fatalf("the %s's starts of task %s after the return = %+v, want the one it had", tc.role, tc.task, again)
			}
			if reviews := startsOfTask(t, pool, root.Key, claim.RoleReviewer, "a"); len(reviews) != 1 || reviews[0].Phase != phase.Reviewing {
				t.Fatalf("a's reviewer's starts after the return = %+v, want one, of reviewing", reviews)
			}
			if back := issueOf(t, pool, engine, root.Key); back.ChildrenWait != nil {
				t.Fatalf("%s after the return holds %+v, want no wait", root.Key, back.ChildrenWait)
			}
		})
	}
	t.Run("an open child of an issue that holds no wait", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"impl-c"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "d", steps: []string{"implementer:d"}, agents: []claim.Agent{"impl-d"}, needs: []string{"c"}, state: record.TaskWaiting})
		seedTaskPRs(t, pool, root.Key, "c")
		mirrorChild(t, pool, cwChild, root.Key, "todo", 1)
		if got := storedIssue(t, pool, root.Key); got.ChildrenWait != nil {
			t.Fatalf("premise: %s holds the wait %+v before d comes due, want none", root.Key, got.ChildrenWait)
		}

		taskMoves(t, pool, engine, root.Key, "c", TriggerImplementationReady, "")
		if done := tasksOf(t, pool, engine, root.Key)["c"]; done.State != record.TaskDone {
			t.Fatalf("task c after its implementation is %s, want done: it does not merge, and its one step passed", done.State)
		}

		if starts := startsOfTask(t, pool, root.Key, claim.RoleImplementer, "d"); len(starts) != 1 || starts[0].Phase != phase.Implementing {
			t.Errorf("the implementer's starts of task d while the child is open = %+v, want one of implementing: no unbound child holds a plan of two", starts)
		}
		if got := storedIssue(t, pool, root.Key); got.ChildrenWait != nil {
			t.Errorf("%s while the child is open holds the wait %+v, want none: its open child binds no task", root.Key, got.ChildrenWait)
		}
	})
}

// Each existing move that opens a generation of an issue clears its wait on its open children with
// the wait's owner, so no task of the new generation, of the owner's name or another, takes it:
// the adoption of a todo member, which writes a fresh record (enterChild), the adoption of a member
// parked at done (moveIntoTree), a child's re-entry (ReenterChild) and a next change
// (StartNextChange). A write that raises the generation and keeps the wait is refused by the store
// before it writes (record.Store.PutStanding). Each case seeds a parent waiting, its one task a the
// owner, holding implementing; the re-admissions, ordinary and of a carried orphan, are admission's
// (admit's readmit) and are held there.
//
// The fault it catches is a move that keeps the old wait and owner, or names a task of the new
// generation as its owner.
func TestEveryGenerationAdvanceClearsTheChildWaitOwner(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		advance func(ctx context.Context, tx pgx.Tx, engine *Engine, issue record.Issue, root record.Issue) error
		refused bool
	}{
		{name: "adoption of a todo member", advance: func(ctx context.Context, tx pgx.Tx, engine *Engine, issue, root record.Issue) error {
			issue.Status = "todo"
			return engine.moveIntoTree(ctx, tx, issue, root, intake.AdoptedChild{Issue: issue.Key, Parent: root.Key})
		}},
		{name: "adoption of a member parked at done", advance: func(ctx context.Context, tx pgx.Tx, engine *Engine, issue, root record.Issue) error {
			return engine.moveIntoTree(ctx, tx, issue, root, intake.AdoptedChild{Issue: issue.Key, Parent: root.Key})
		}},
		{name: "re-entry of a child", advance: func(ctx context.Context, tx pgx.Tx, engine *Engine, issue, _ record.Issue) error {
			return engine.ReenterChild(ctx, tx, issue, RecordedFact(issue))
		}},
		{name: "next change", advance: func(ctx context.Context, tx pgx.Tx, engine *Engine, issue, _ record.Issue) error {
			_, err := engine.StartNextChange(ctx, tx, issue, nil, ChangeInPlace(issue))
			return err
		}},
		{name: "a write of the next generation that keeps the wait", refused: true,
			advance: func(ctx context.Context, tx pgx.Tx, engine *Engine, issue, _ record.Issue) error {
				next := issue
				next.Generation++
				if err := engine.store.CarryPlan(ctx, tx, issue.Key, issue.Generation, next.Generation, true); err != nil {
					return err
				}
				return recordtest.WriteIssue(ctx, tx, engine.store, next)
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRootOf(t, pool, "LEGION-300", phase.Implementing)
			waiting := cwSeedWaiting(t, pool, cwParent, phase.Implementing)
			seedTreeLifecycle(t, pool, cwParent)
			before := storedIssue(t, pool, cwParent)
			if before.ChildrenWait == nil || before.ChildrenWait.Owner.String() != "default" {
				t.Fatalf("premise: %s holds the wait %+v, want one of its one task, default", cwParent, before.ChildrenWait)
			}
			err := store.TransactScoped(engine.OpenFact(t.Context()), testpg.ForProject(pool), "the test's fact", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
				issue, err := engine.store.Issue(ctx, tx, waiting.Key)
				if err != nil || issue == nil {
					return fmt.Errorf("read %s: %v", waiting.Key, err)
				}
				if err := tc.advance(ctx, tx, engine, *issue, root); err != nil {
					return err
				}
				return engine.SettleFact(ctx, tx)
			})
			after := storedIssue(t, pool, cwParent)
			if tc.refused {
				if err == nil || !strings.Contains(err.Error(), "generation") {
					t.Fatalf("a write of %s's next generation that keeps its wait = %v, want the store's refusal", cwParent, err)
				}
				if after.Generation != before.Generation || !sameOwnedWait(after.ChildrenWait, before.ChildrenWait) {
					t.Fatalf("%s after the refused write = generation %d holding %+v, want generation %d with the wait unchanged",
						cwParent, after.Generation, after.ChildrenWait, before.Generation)
				}
				return
			}
			if err != nil {
				t.Fatalf("the %s of %s: %v", tc.name, cwParent, err)
			}
			if after.Generation <= before.Generation || after.ChildrenWait != nil {
				t.Fatalf("%s after the %s = generation %d holding %+v, want a later generation than %d holding no wait",
					cwParent, tc.name, after.Generation, after.ChildrenWait, before.Generation)
			}
			stored, err := record.NewStore().Plan(t.Context(), mustBegin(t, pool), cwParent, after.Generation)
			if err != nil {
				t.Fatalf("read the plan of %s at generation %d: %v", cwParent, after.Generation, err)
			}
			if stored == nil {
				return
			}
			for task := range tasksIn(stored) {
				if record.StartHeldByChildren(after, stored, task, phase.Implementing) {
					t.Fatalf("task %s of %s's generation %d is held by a wait, want none to take the old one", task, cwParent, after.Generation)
				}
			}
		})
	}
}

// mustBegin is a read-only transaction on pool that the test's cleanup rolls back.
func mustBegin(t *testing.T, pool *pgxpool.Pool) pgx.Tx {
	t.Helper()
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin a read: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}
