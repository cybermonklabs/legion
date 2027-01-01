package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// stoppedVerifyingRoot is a root whose own pull request merged, so m verifies (rootVerifyingBesideTester), and
// whose passed task t the architect then stopped: the root stands held for the stopped task, verifying.
func stoppedVerifyingRoot(t *testing.T) *waitRig {
	t.Helper()
	rig, gen := rootVerifyingBesideTester(t, false)
	mustTake(t, "the architect's stop while m verifies", rig.fact(ownersStop(t, rig.issue(waitRoot), "t")))
	held := rig.issue(waitRoot)
	if held.Phase != phase.Held || !record.HeldFor(held, record.HoldTaskStopped) || held.OwnState != record.IssueVerifying ||
		held.Generation != gen || held.Readmittable() {
		t.Fatalf("setup: after the stop of t, %s stands in %s (hold %+v) with own state %q at generation %d, readmittable %t; "+
			"want held for the stopped task, verifying, at %d, not readmittable", waitRoot, held.Phase, held.Hold, held.OwnState,
			held.Generation, held.Readmittable(), gen)
	}
	return rig
}

// doneWrites answers the status rows queued for the root that write done.
func doneWrites(t *testing.T, rig *waitRig) []record.StatusWrite {
	t.Helper()
	var done []record.StatusWrite
	for _, write := range statusWrites(t, rig.pool, waitRoot) {
		if write.Status == record.DoneStatus {
			done = append(done, write)
		}
	}
	return done
}

// INFRA-10393's edge path: releaseStoppedRoot (engine_retry.go:85) writes back repairStatus(issue.Status), the
// status the daemon's record keeps, over a person's todo on a root held for a stopped task while a task of the
// root verifies. A cancelled close is a stop (envoy issuekit/issue_stop_fanout.go), so a person's close of such
// a root and then the person's todo could write "done" back, as an ordinary close by the daemon's token, which
// Dispatch now refuses while a generated production task has no report at its merge.
//
// It cannot. The record reads done only once the daemon took a done close (engine_dispatch.go:219), and that
// close leaves a root readmittable, lingering or at phase done (leaveHolding: stopsWork is false for done). A
// todo on a readmittable root is admission's, and releaseStoppedRoot runs only for a root that is not
// readmittable (engine_dispatch.go:252). The control seeds the record at done without the close, the one state
// in which releaseStoppedRoot would write done back, and shows that the probe sees that write.
func TestAPersonsTodoAfterTheCloseOfAStoppedVerifyingRootWritesNoDone(t *testing.T) {
	t.Parallel()
	t.Run("control: a record at done is written back as done", func(t *testing.T) {
		t.Parallel()
		rig := stoppedVerifyingRoot(t)
		if _, err := rig.pool.Exec(t.Context(), "update issues set status = 'done' where key = $1", waitRoot); err != nil {
			t.Fatalf("seed a done record status: %v", err)
		}
		if before := doneWrites(t, rig); len(before) != 0 {
			t.Fatalf("setup: %s already queues done writes %+v", waitRoot, before)
		}
		held := rig.issue(waitRoot)
		if result := rig.fact(rootTodo(held)); result.Refusal != nil {
			t.Fatalf("UNKNOWN: the todo was refused: %+v", result.Refusal)
		}
		want := record.OrdinaryStatusWrite(record.DoneStatus, "todo", "")
		if got := doneWrites(t, rig); len(got) != 1 || got[0] != want {
			t.Fatalf("control: the todo on %s held for t's stop with its record at done queued done writes %+v; want one %+v, "+
				"or the probe below cannot see a done written back", waitRoot, got, want)
		}
	})
	t.Run("a person's close, then the person's todo", func(t *testing.T) {
		t.Parallel()
		rig := stoppedVerifyingRoot(t)
		held := rig.issue(waitRoot)
		seq := held.LastDispatchSeq + 1
		if result := rig.fact(intake.DispatchIssue{Key: waitRoot, ResolvedRepo: held.Repo, Seq: seq, Type: "issue.closed",
			Status: record.DoneStatus, Title: held.Title, Rank: held.Rank, StatusChanged: true, PersonActor: "smoke",
			CancelledCloseSeq: seq}); result.Refusal != nil {
			t.Fatalf("UNKNOWN: the person's close was refused: %+v", result.Refusal)
		}
		closed := rig.issue(waitRoot)
		t.Logf("after the person's close: %s in %s, status %q, readmittable %t, lingers until %v, hold %+v; done writes %+v",
			waitRoot, closed.Phase, closed.Status, closed.Readmittable(), closed.LingerUntil, closed.Hold, doneWrites(t, rig))
		if closed.Status != record.DoneStatus {
			t.Fatalf("UNKNOWN: after the person's close the record reads %q, want done: the close did not take", closed.Status)
		}
		if !closed.Readmittable() {
			t.Errorf("after the person's close %s is not readmittable (%s, lingers until %v), so a todo reaches releaseStoppedRoot "+
				"with the record at done", waitRoot, closed.Phase, closed.LingerUntil)
		}
		before := len(doneWrites(t, rig))
		todo := rootTodo(closed)
		todo.StatusChanged, todo.PersonActor = true, "smoke"
		if result := rig.fact(todo); result.Refusal != nil {
			t.Fatalf("UNKNOWN: the person's todo was refused: %+v", result.Refusal)
		}
		after := rig.issue(waitRoot)
		got := doneWrites(t, rig)
		t.Logf("after the person's todo: %s in %s, status %q, readmittable %t; status writes %+v", waitRoot, after.Phase,
			after.Status, after.Readmittable(), statusWrites(t, rig.pool, waitRoot))
		if len(got) != before {
			t.Errorf("the person's todo after the close of %s queued done writes %+v (had %d); want none: the daemon would "+
				"write done back over the person's reopen", waitRoot, got, before)
		}
	})
}
