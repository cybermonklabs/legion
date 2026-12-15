package workflow

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// testerRow is the tester's row of LEGION-208 as the store holds it: the completion the testing
// move decides on, with the moment it was taken (CompletedAt).
func (r *statesRig) testerRow() record.PhaseRow {
	r.t.Helper()
	var row record.PhaseRow
	seedRecord(r.t, r.pool, func(tx pgx.Tx) error {
		rows, err := record.NewStore().Phases(r.t.Context(), tx, "LEGION-208")
		row = record.PhaseRowOf(rows, claim.RoleTester)
		return err
	})
	if !row.Completed() {
		r.t.Fatalf("the tester's row of LEGION-208 = %+v, want a completed one", row)
	}
	return row
}

// afterCompletion is the moment d after the tester's completion was taken.
func (r *statesRig) afterCompletion(d time.Duration) time.Time {
	r.t.Helper()
	return r.testerRow().CompletedAt.Add(d)
}

// read applies a GitHub read of pull request #42 that found it at head, mergeable and clean, as
// answered at at, through the mergeability fact both of the daemon's readers apply.
func (r *statesRig) read(head string, at time.Time) {
	r.t.Helper()
	fact := intake.PullRequestMergeability{Repo: statesRepo, Number: 42, HeadSHA: head, Mergeable: record.MergeabilityMergeable,
		MergeState: record.MergeStateClean, ReadAt: at}
	if result, err := intake.ApplyFact(r.t.Context(), r.pool, "github", fmt.Sprintf("read-%s-%s", head, at.Format(time.RFC3339Nano)), fact, r.engine, admissionStub{}); err != nil || result.Refusal != nil {
		r.t.Fatalf("apply the read of %s at %s: %+v, %v", head, at, result.Refusal, err)
	}
}

// synchronize applies GitHub's synchronize of pull request #42 from before to after.
func (r *statesRig) synchronize(before, after string) {
	r.t.Helper()
	fact := intake.PullRequestSynchronized{Repo: statesRepo, Number: 42, Branch: "legion/LEGION-208", Before: before, HeadSHA: after}
	if result, err := intake.ApplyFact(r.t.Context(), r.pool, "github", fmt.Sprintf("synchronize-%s-%s", before, after), fact, r.engine, admissionStub{}); err != nil || result.Refusal != nil {
		r.t.Fatalf("apply the synchronize from %s to %s: %+v, %v", before, after, result.Refusal, err)
	}
}

// headReads is how many reads of the pull request after the tester's completion
// (record.TestingHeadRead) LEGION-208's outbox holds.
func (r *statesRig) headReads() int {
	r.t.Helper()
	return len(issueOutboxOf(r.t, r.pool, "LEGION-208", string(record.OutboxKindTestingHeadRead)))
}

// seedHeadAt records pull request #42 open at head, read at readAt (zero for no read).
func (r *statesRig) seedHeadAt(head string, readAt time.Time) {
	r.t.Helper()
	seedPR(r.t, r.pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: statesRepo, Number: 42, Branch: "legion/LEGION-208",
		HeadSHA: head, CheckedHead: head, Failing: []string{}, StateReadAt: readAt})
}

// The tester tested C, and k3, a CI check, has no result there while its job has not ended. A
// pull request the record holds at another head D left C only when a GitHub read of it answered
// after the tester's completion found it at D: then k3 fails, naming D. A record at D with no
// such read can be a cleanup push of the tester's whose synchronize has not arrived, so the move
// waits for the head, tells the architect so, and writes a durable read of the pull request. A
// read answered before the completion decides nothing. At the bound of that read with no answer
// the architect is told once that the move holds the task, and the task stays in testing. Reading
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
		if got := r.headReads(); got != want {
			r.t.Fatalf("after %s the outbox holds %d reads of the pull request after the completion, want %d", after, got, want)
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
		r.waitsFor(headOne, waitsForChecks, "k3")
		rows(r, "the completion", 0)
	})

	t.Run("a cleanup head the record has not reached waits for the read, and the read keeps the wait", func(t *testing.T) {
		r := newRig(t)
		r.states(headTwo, 1, passOf("k1", "tester"), passOf("k2", "tester"), waiting)
		r.complete(headTwo, 3)
		r.waitsFor(headTwo, waitsForHead, "k3")
		rows(r, "the completion", 1)
		row := r.testerRow()
		queued := issueOutboxOf(t, r.pool, "LEGION-208", string(record.OutboxKindTestingHeadRead))[0]
		payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: queued.id, Kind: record.OutboxKindTestingHeadRead, Issue: "LEGION-208", Payload: queued.payload})
		if err != nil {
			t.Fatalf("decode the read of the pull request: %v", err)
		}
		read, ok := payload.(record.TestingHeadRead)
		if !ok || read.Repo != statesRepo || read.Number != 42 || read.Task != row.StepTask || read.Entry != row.Entry || read.Tested != headTwo ||
			!read.CompletedAt.Equal(row.CompletedAt) {
			t.Fatalf("the read of the pull request = %#v, want %s#42 of task %q, entry %d, tested %s, completed at %s",
				payload, statesRepo, row.StepTask, row.Entry, headTwo, row.CompletedAt)
		}
		if due := r.engine.now().Add(testingHeadReadAfter); !queued.nextAt.Equal(due) {
			t.Fatalf("the read of the pull request is due at %s, want %s", queued.nextAt, due)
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
		r.waitsFor(headOne, waitsForHead, "k3")
		rows(r, "the completion", 1)
		r.read(headTwo, r.afterCompletion(time.Second))
		movedBack(r, headOne, headTwo)
	})

	t.Run("a read answered before the completion decides nothing", func(t *testing.T) {
		r := newRig(t)
		r.seedHeadAt(headTwo, r.engine.now().Add(-time.Minute))
		r.states(headOne, 1, passOf("k1", "tester"), passOf("k2", "tester"), waiting)
		r.complete(headOne, 3)
		r.waitsFor(headOne, waitsForHead, "k3")
		rows(r, "the completion", 1)
	})

	t.Run("a state event after the observed departure sends the task back", func(t *testing.T) {
		r := newRig(t)
		r.seedHeadAt(headTwo, time.Time{})
		r.states(headOne, 1, passOf("k1", "tester"), passOf("k2", "tester"), waiting)
		r.complete(headOne, 4)
		r.waitsFor(headOne, waitsForFence)
		rows(r, "the completion", 1)
		r.read(headTwo, r.afterCompletion(time.Second))
		assertPhase(t, r.pool, phase.Testing)
		r.states(headOne, 4, waiting)
		movedBack(r, headOne, headTwo)
	})

	t.Run("a push after a return to the tested head waits for its own read", func(t *testing.T) {
		r := newRig(t)
		r.states(headOne, 1, passOf("k1", "tester"), passOf("k2", "tester"), waiting)
		r.complete(headOne, 3)
		r.waitsFor(headOne, waitsForChecks, "k3")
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
		r.waitsFor(headOne, waitsForChecks, "k3")
		if result, err := intake.ApplyFact(t.Context(), r.pool, "github", "close-tested",
			intake.PullRequestClosed{Repo: statesRepo, Number: 42, HeadSHA: headOne}, r.engine, admissionStub{}); err != nil || result.Refusal != nil {
			t.Fatalf("close the pull request at the tested head: %+v, %v", result.Refusal, err)
		}
		if result, err := intake.ApplyFact(t.Context(), r.pool, "github", "reopen-away",
			intake.PullRequestOpened{Repo: statesRepo, Number: 42, Branch: "legion/LEGION-208", HeadSHA: headTwo, Reopened: true},
			r.engine, admissionStub{}); err != nil || result.Refusal != nil {
			t.Fatalf("reopen the pull request at another head: %+v, %v", result.Refusal, err)
		}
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
		r.waitsFor(headOne, waitsForHead, "k3")
		row := r.testerRow()
		unread := func(id string, completedAt time.Time) {
			t.Helper()
			fact := intake.TestingHeadUnread{Issue: "LEGION-208", Task: row.StepTask, Repo: statesRepo, Tested: headOne, Number: 42,
				Entry: row.Entry, CompletedAt: completedAt}
			if result, err := intake.ApplyFact(t.Context(), r.pool, "outbox", id, fact, r.engine, admissionStub{}); err != nil || result.Refusal != nil {
				t.Fatalf("apply the end of the read with no read: %+v, %v", result.Refusal, err)
			}
		}
		told := func(after string) {
			t.Helper()
			assertPhase(t, r.pool, phase.Testing)
			if starts := len(superviseRowsOf(t, r.pool, "LEGION-208", "start")); starts != 0 {
				t.Fatalf("after %s %d workers started, want none", after, starts)
			}
			notices := noticesOf(t, r.pool, "LEGION-208", "phase-finished")
			if len(notices) != 2 {
				t.Fatalf("after %s the phase-finished notices = %+v, want the completion's and the bound's", after, notices)
			}
			bound := notices[1]
			if bound.Role != claim.RoleTester || bound.Phase != phase.Testing || bound.Head != headOne || bound.WaitsFor != waitsForHeadUnread ||
				!slices.Equal(bound.Waiting, []string{"k3"}) || len(bound.Failing) != 0 || !strings.Contains(bound.Reason, headTwo) {
				t.Fatalf("after %s the bound's notice = %+v, want the tester's of testing at %s, waits_for %q, waiting k3, naming %s",
					after, bound, headOne, waitsForHeadUnread, headTwo)
			}
		}
		unread("testing-head-unread:LEGION-208:1", row.CompletedAt)
		told("the bound")
		unread("testing-head-unread:LEGION-208:2", row.CompletedAt.Add(-time.Minute))
		told("the bound of an earlier completion")
	})

	t.Run("with the setting on the former head changes nothing and owes no read", func(t *testing.T) {
		r := newStatesRig(t, phase.Testing)
		r.engine.cfg.TestingLeavesCI = true
		r.seedHeadAt(headTwo, time.Time{})
		r.states(headOne, 1, passOf("k1", "tester"), passOf("k2", "tester"), waiting)
		r.complete(headOne, 3)
		assertPhase(t, r.pool, phase.Reviewing)
		rows(r, "the completion", 0)
	})
}
