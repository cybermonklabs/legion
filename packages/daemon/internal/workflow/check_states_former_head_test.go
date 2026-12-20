package workflow

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// The tester tested C, and k3, a CI check, has no result there while its job has not ended. A
// pull request the record holds at another head D left C only when a GitHub read of it answered
// after the tester's report found it at D: then k3 fails, naming D. A record at D with no such
// read can be a cleanup push of the tester's whose synchronize has not arrived, so the move waits
// for the head, tells the architect so, and writes a durable read of the pull request. A read
// answered before the report decides nothing. At the bound of that read with no answer the
// architect is told once that the move holds the task, and the task stays in testing. Reading
// only the checks no CI job runs, the move owes no read.
func TestTheTestingMoveDecidesAFormerHeadOnAReadAfterTheCompletion(t *testing.T) {
	t.Parallel()
	waiting := ofSet(inCI(stateOf("k3", "no", "no_result"), "not_completed"), "k1", "k2", "k3")
	passed := ofSet(inCI(passOf("k3", "ci"), "success"), "k1", "k2", "k3")
	newRig := func(t *testing.T) *statesRig {
		t.Helper()
		r := newStatesRig(t, phase.Testing)
		r.engine.cfg.TestingLeavesCI = false
		return r
	}
	rows := func(r *statesRig, after string, want int) {
		r.t.Helper()
		if got := len(r.headReads()); got != want {
			r.t.Fatalf("after %s the outbox holds %d reads of the pull request after the report, want %d", after, got, want)
		}
	}
	movedBack := func(r *statesRig, tested, recorded string) {
		r.t.Helper()
		failing := failingOf("k3", "no", "no_result")
		failing.MovedTo = recorded
		r.movedBackFailing(tested, failing)
		r.taskNames([]string{"k3"}, "k1", "k2")
		if task := startTask(r.t, r.pool, claim.RoleImplementer); !strings.Contains(task, tested) || !strings.Contains(task, recorded) {
			r.t.Fatalf("the implementer's task %q does not name both %s and %s", task, tested, recorded)
		}
	}

	t.Run("the record at the tested head waits and owes no read", func(t *testing.T) {
		r := newRig(t)
		r.states(headOne, 1, passOf("k1", "tester"), passOf("k2", "tester"), waiting)
		r.complete(headOne, 3)
		r.waitsFor(headOne, coreworkflow.WaitsForChecks, "k3")
		rows(r, "the report", 0)
	})

	t.Run("a cleanup head the record has not reached waits for the read, and the read keeps the wait", func(t *testing.T) {
		r := newRig(t)
		r.states(headTwo, 1, passOf("k1", "tester"), passOf("k2", "tester"), waiting)
		r.complete(headTwo, 3)
		r.waitsFor(headTwo, coreworkflow.WaitsForHead, "k3")
		rows(r, "the report", 1)
		row := r.testerRow()
		queued := r.headReads()[0]
		read := queued.payload
		// A run with no plan rows is its one task, which the core names defaultTask.
		if read.Repo != statesRepo || read.Number != 42 || read.Task != defaultTask || read.Entry != row.Entry || read.Tested != headTwo ||
			!read.CompletedAt.Equal(row.CompletedAt) || read.Record != row.HandoffRecord || read.Serial != 3 {
			t.Fatalf("the read of the pull request = %#v, want %s#42 of task %q, entry %d, tested %s, completed at %s, record %s at serial 3",
				read, statesRepo, defaultTask, row.Entry, headTwo, row.CompletedAt, row.HandoffRecord)
		}
		if due := r.engine.now().Add(testingHeadReadAfter); !queued.due.Equal(due) {
			t.Fatalf("the read of the pull request is due at %s, want %s", queued.due, due)
		}
		r.synchronize(headOne, headTwo)
		r.read(headTwo, r.afterCompletion(time.Second))
		assertPhase(t, r.pool, phase.Testing)
		rows(r, "the synchronize onto the cleanup head and its read", 1)
		r.states(headTwo, 4, passed)
		assertPhase(t, r.pool, phase.Reviewing)
	})

	t.Run("a read after the completion at the recorded head sends the task back", func(t *testing.T) {
		r := newRig(t)
		r.seedHeadAt(headTwo, time.Time{})
		r.states(headOne, 1, passOf("k1", "tester"), passOf("k2", "tester"), waiting)
		r.complete(headOne, 3)
		r.waitsFor(headOne, coreworkflow.WaitsForHead, "k3")
		rows(r, "the report", 1)
		r.read(headTwo, r.afterCompletion(time.Second))
		movedBack(r, headOne, headTwo)
	})

	t.Run("a read answered before the completion decides nothing", func(t *testing.T) {
		r := newRig(t)
		r.seedHeadAt(headTwo, r.engine.now().Add(-time.Minute))
		r.states(headOne, 1, passOf("k1", "tester"), passOf("k2", "tester"), waiting)
		r.complete(headOne, 3)
		r.waitsFor(headOne, coreworkflow.WaitsForHead, "k3")
		rows(r, "the report", 1)
	})

	t.Run("a state event after the observed departure sends the task back", func(t *testing.T) {
		r := newRig(t)
		r.seedHeadAt(headTwo, time.Time{})
		r.states(headOne, 1, passOf("k1", "tester"), passOf("k2", "tester"), waiting)
		r.complete(headOne, 4)
		r.waitsFor(headOne, coreworkflow.WaitsForFence)
		rows(r, "the report", 1)
		r.read(headTwo, r.afterCompletion(time.Second))
		assertPhase(t, r.pool, phase.Testing)
		r.states(headOne, 4, waiting)
		movedBack(r, headOne, headTwo)
	})

	t.Run("a push after a return to the tested head waits for its own read", func(t *testing.T) {
		r := newRig(t)
		r.states(headOne, 1, passOf("k1", "tester"), passOf("k2", "tester"), waiting)
		r.complete(headOne, 3)
		r.waitsFor(headOne, coreworkflow.WaitsForChecks, "k3")
		r.synchronize(headOne, headTwo)
		assertPhase(t, r.pool, phase.Testing)
		rows(r, "the push away from the tested head", 1)
		r.synchronize(headTwo, headOne)
		assertPhase(t, r.pool, phase.Testing)
		r.read(headOne, r.afterCompletion(time.Second))
		assertPhase(t, r.pool, phase.Testing)
		r.synchronize(headOne, headThree)
		assertPhase(t, r.pool, phase.Testing)
		rows(r, "the push after the return", 2)
		r.read(headThree, r.afterCompletion(2*time.Second))
		movedBack(r, headOne, headThree)
	})

	t.Run("a reopen at another head waits for the read", func(t *testing.T) {
		r := newRig(t)
		r.states(headOne, 1, passOf("k1", "tester"), passOf("k2", "tester"), waiting)
		r.complete(headOne, 3)
		r.waitsFor(headOne, coreworkflow.WaitsForChecks, "k3")
		r.apply("github", "close-tested", intake.PullRequestClosed{Repo: statesRepo, Number: 42, HeadSHA: headOne})
		r.apply("github", "reopen-away", intake.PullRequestOpened{Repo: statesRepo, Number: 42, Branch: "legion/LEGION-208", HeadSHA: headTwo, Reopened: true})
		assertPhase(t, r.pool, phase.Testing)
		rows(r, "the reopen", 1)
		r.read(headTwo, r.afterCompletion(time.Second))
		movedBack(r, headOne, headTwo)
	})

	t.Run("the bound tells the architect once and keeps the step", func(t *testing.T) {
		r := newRig(t)
		r.seedHeadAt(headTwo, time.Time{})
		r.states(headOne, 1, passOf("k1", "tester"), passOf("k2", "tester"), waiting)
		r.complete(headOne, 3)
		r.waitsFor(headOne, coreworkflow.WaitsForHead, "k3")
		queued := r.headReads()[0]
		unread := func(id string, row int64, completedAt time.Time) {
			t.Helper()
			wait := queued.payload.TestingWait
			wait.CompletedAt = completedAt
			r.apply("outbox", id, intake.TestingHeadUnread{Issue: "LEGION-208", Row: row, Wait: wait})
		}
		told := func(after string) {
			t.Helper()
			assertPhase(t, r.pool, phase.Testing)
			if starts := len(superviseRowsOf(t, r.pool, "LEGION-208", "start")); starts != 0 {
				t.Fatalf("after %s %d workers started, want none", after, starts)
			}
			notices := noticesOf(t, r.pool, "LEGION-208", "phase-finished")
			if len(notices) != 2 {
				t.Fatalf("after %s the phase-finished notices = %+v, want the report's and the bound's", after, notices)
			}
			bound := notices[1]
			if bound.Role != claim.RoleTester || bound.Phase != phase.Testing || bound.Head != headOne || bound.WaitsFor != coreworkflow.WaitsForHeadUnread ||
				!slices.Equal(bound.Waiting, []string{"k3"}) || len(bound.Failing) != 0 || !strings.Contains(bound.Reason, headTwo) {
				t.Fatalf("after %s the bound's notice = %+v, want the tester's of testing at %s, waits_for %q, waiting k3, naming %s",
					after, bound, headOne, coreworkflow.WaitsForHeadUnread, headTwo)
			}
		}
		completedAt := queued.payload.CompletedAt
		unread(fmt.Sprintf("testing-head-unread:LEGION-208:%d", queued.id), queued.id, completedAt)
		told("the bound")
		unread(fmt.Sprintf("testing-head-unread:LEGION-208:%d", queued.id+1), queued.id+1, completedAt.Add(-time.Minute))
		told("the bound of an earlier completion")
	})

	t.Run("with the setting on the former head changes nothing and owes no read", func(t *testing.T) {
		r := newStatesRig(t, phase.Testing)
		r.engine.cfg.TestingLeavesCI = true
		r.seedHeadAt(headTwo, time.Time{})
		r.states(headOne, 1, passOf("k1", "tester"), passOf("k2", "tester"), waiting)
		r.complete(headOne, 3)
		assertPhase(t, r.pool, phase.Reviewing)
		rows(r, "the report", 0)
	})
}
