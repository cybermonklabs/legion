package workflow

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The tests of the close-wait-no-result notice of a production check's close
// (dispatch://LINUX-3318): it is judged from the first usable read that Dispatch answered after
// the close, by the read's own time (ReadAt) and not by the time the daemon applied it, and it is
// sent once, with the text the release before sent at the close. Each drives the waitRig of
// close_wait_test.go with the tester as the project's production check.

// The base's text of the notice, which a judgement at a fresh read keeps: a close recorded and a
// close not_run with c-after still without a pass, and a close not_run with every check passing.
const (
	toldRecordedNoPass = "The production check of LEGION-208 closed as recorded, at generation 3 and merge commit " + waitRootMerge +
		". These checks have no pass:\n- c-after (no, no_result)\nLEGION-208 stays open in verifying. Read what its close waits for in close-wait.md."
	toldNotRunNoPass = "The production check of LEGION-208 closed as not_run, at generation 3 and merge commit " + waitRootMerge +
		". These checks have no pass:\n- c-after (no, no_result)\nLEGION-208 stays open in verifying. Read what its close waits for in close-wait.md."
	toldNotRun = "The production check of LEGION-208 closed as not_run, at generation 3 and merge commit " + waitRootMerge +
		". LEGION-208 stays open in verifying. Read what its close waits for in close-wait.md."
)

// failedRead is the outbox's read of issue's checks coming back failed, begun a minute after the
// clock stood, as read's is.
func (r *waitRig) failedRead(issue, failure string) {
	r.t.Helper()
	r.now = r.now.Add(time.Minute)
	r.fact(intake.CloseChecksRead{Issue: issue, Generation: waitGeneration, ReadAt: r.now, Failure: failure})
}

// newestRead is issue's newest stored read of its checks, failing the test where none is stored.
func (r *waitRig) newestRead(issue string) record.CheckRead {
	r.t.Helper()
	var read *record.CheckRead
	seedRecord(r.t, r.pool, func(tx pgx.Tx) error {
		var err error
		read, err = record.NewStore().NewestCheckRead(r.t.Context(), tx, issue)
		return err
	})
	if read == nil {
		r.t.Fatalf("%s has no stored read of its checks", issue)
	}
	return *read
}

// toldNoResult fails the test unless the root's close-wait-no-result notices are want, in order,
// each told to the owning architect: no want is none. at says when the test reads them.
func (r *waitRig) toldNoResult(at string, want ...string) {
	r.t.Helper()
	notices := noticesOfKind(r.t, r.pool, waitRoot, "close-wait-no-result")
	reasons := make([]string, 0, len(notices))
	for _, notice := range notices {
		if notice.Role != claim.RoleArchitect {
			r.t.Fatalf("a close-wait-no-result notice %s is told to %q, want the owning architect: %+v", at, notice.Role, notice)
		}
		reasons = append(reasons, notice.Reason)
	}
	if !slices.Equal(reasons, want) {
		r.t.Fatalf("close-wait-no-result notices %s = %q, want %q", at, reasons, want)
	}
}

// closedAs fails the test unless the root's production check is closed with outcome at look looks.
func (r *waitRig) closedAs(outcome record.CheckOutcome, looks int) {
	r.t.Helper()
	if check := r.check(waitRoot); check.Open() || check.Outcome != outcome || check.Looks != looks {
		r.t.Fatalf("the production check = %+v, want it closed %s at look %d", check, outcome, looks)
	}
}

// closedBetweenReads is a rig in dispatch://INFRA-7389's order: the stored read shows c-after with
// no result, the pass is recorded in Dispatch, whose event asks for a read, and that read has been
// claimed and is still in flight when the tester reports the pass, which closes the check recorded.
// The close tells nobody and queues the read that judges it, due now.
func closedBetweenReads(t *testing.T) *waitRig {
	t.Helper()
	rig := newWaitRig(t, claim.RoleTester)
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
	rig.fact(intake.DispatchResultChanged{Key: waitRoot, Seq: 50, ResultID: "result-pass", Check: "c-after", Verdict: "pass"})
	rig.ranOut(waitRoot, "close_read")
	rig.report(waitRoot, 1, "pass", "the check passed in production", nil)
	rig.closedAs(record.CheckRecorded, 1)
	rig.stands(waitRoot, phase.Verifying, "testing")
	rig.toldNoResult("at the close, whose newest read was made before the pass")
	if rows := issueOutboxOf(t, rig.pool, waitRoot, "close_read"); len(rows) != 1 || rows[0].nextAt.After(rig.now) {
		t.Fatalf("close_read rows after the close = %+v, want the close's one read, due by %s", rows, rig.now)
	}
	return rig
}

// A production check that closes with a pass between two reads of Dispatch draws no false notice,
// and the issue still closes (dispatch://LINUX-3318 R1, R3). The stored read is older than the
// pass, so the close tells nobody and waits for the read it queued, and that read, in which each
// check passes, closes the issue with no notice. A read Dispatch answered at or before the close,
// which the daemon applies after the close and ahead of the read the close queued, decides nothing:
// it tells nobody and leaves the judgement owed. The read made after the close then judges it: it
// closes the issue with no notice where each check passes, and tells the owning architect once
// where c-after still has no pass.
func TestAProductionCloseWaitsForAFreshRead(t *testing.T) {
	t.Parallel()
	t.Run("the read the close queued", func(t *testing.T) {
		t.Parallel()
		rig := closedBetweenReads(t)
		rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
		closedOnChecks(t, rig, waitRoot)
		rig.toldNoResult("once the read the close queued closed the issue")
	})
	for _, inFlight := range []struct {
		name   string
		before time.Duration
	}{
		{name: "a read made at the close"},
		{name: "a read made before the close", before: time.Second},
	} {
		for _, fresh := range []struct {
			name  string
			block dispatch.CheckBlock
			told  []string
		}{
			{name: "each check passes", block: passing("c-after", waitRootMerge)},
			{name: "a check has no pass", block: noResult("c-after", waitRootMerge), told: []string{toldRecordedNoPass}},
		} {
			t.Run(inFlight.name+", then a read after it in which "+fresh.name, func(t *testing.T) {
				t.Parallel()
				rig := closedBetweenReads(t)
				closed := *rig.check(waitRoot).ClosedAt
				readAt := closed.Add(-inFlight.before)
				answer := answerOf(waitRoot, nil, noResult("c-after", waitRootMerge))
				rig.fact(intake.CloseChecksRead{Issue: waitRoot, Generation: waitGeneration, ReadAt: readAt, Answer: &answer})
				if read := rig.newestRead(waitRoot); !read.ReadAt.Equal(readAt) || !read.RecordedAt.After(closed) {
					t.Fatalf("the newest read = %+v, want the read made at %s, stored after the close at %s", read, readAt, closed)
				}
				rig.stands(waitRoot, phase.Verifying, "testing")
				rig.toldNoResult("after a read made no later than the close, applied after it")
				rig.read(waitRoot, answerOf(waitRoot, nil, fresh.block))
				if fresh.told == nil {
					closedOnChecks(t, rig, waitRoot)
				} else {
					rig.stands(waitRoot, phase.Verifying, "testing")
				}
				rig.toldNoResult("after the read made after the close", fresh.told...)
			})
		}
	}
}

// The notice a fresh read judges reaches the owning architect once, with the text the release
// before sent at the close (dispatch://LINUX-3318 R2). The first usable read Dispatch answered
// after the close sends it where a check has no pass, whatever the stored read before the close
// showed, or where the check closed not_run. A read that fails leaves it to the next usable read,
// and no later read, usable or failed, sends it again. After a not_run close with every check
// passing, that read also opens the further look (lookAfterNotRunRead), and the issue waits in
// verifying until that look reports and the read after it closes the issue.
func TestAFreshReadTellsTheProductionCloseOnce(t *testing.T) {
	t.Parallel()
	t.Run("a recorded close and a read in which a check has no pass", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, claim.RoleTester)
		mergedRoot(t, rig)
		rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
		rig.report(waitRoot, 1, "pass", "the check passed in production", nil)
		rig.closedAs(record.CheckRecorded, 1)
		rig.toldNoResult("at the close")
		missing := answerOf(waitRoot, nil, noResult("c-after", waitRootMerge))
		rig.read(waitRoot, missing)
		rig.toldNoResult("after the first read after the close", toldRecordedNoPass)
		rig.read(waitRoot, missing)
		rig.toldNoResult("after a second read after the close", toldRecordedNoPass)
		rig.stands(waitRoot, phase.Verifying, "testing")
	})
	t.Run("a not_run close and a read in which a check has no pass", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, claim.RoleTester)
		mergedRoot(t, rig)
		missing := answerOf(waitRoot, nil, noResult("c-after", waitRootMerge))
		rig.read(waitRoot, missing)
		rig.lastLook(waitRoot)
		rig.report(waitRoot, 2, "pending", "the requirement is still unobserved", nil)
		rig.closedAs(record.CheckNotRun, 2)
		rig.toldNoResult("at the close")
		rig.read(waitRoot, missing)
		rig.toldNoResult("after the first read after the close", toldNotRunNoPass)
		rig.read(waitRoot, missing)
		rig.toldNoResult("after a second read after the close", toldNotRunNoPass)
		rig.closedAs(record.CheckNotRun, 2)
		rig.stands(waitRoot, phase.Verifying, "testing")
	})
	t.Run("a not_run close and a read in which each check passes", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, claim.RoleTester)
		mergedRoot(t, rig)
		passes := answerOf(waitRoot, nil, passing("c-after", waitRootMerge))
		rig.read(waitRoot, passes)
		rig.lastLook(waitRoot)
		rig.report(waitRoot, 2, "pending", "the requirement is still unobserved", nil)
		rig.closedAs(record.CheckNotRun, 2)
		rig.toldNoResult("at the close")
		rig.read(waitRoot, passes)
		rig.toldNoResult("after the first read after the close", toldNotRun)
		if check := rig.check(waitRoot); !check.Open() || !check.Last || !check.LookOpen || check.Looks != 3 || check.LastWakeKind != wakeRead {
			t.Fatalf("the check after the first read after the close = %+v, want its last look 3 open, woken by the read", check)
		}
		rig.stands(waitRoot, phase.Verifying, "testing")
		rig.read(waitRoot, passes)
		rig.toldNoResult("after a second read while the look is open", toldNotRun)
		if check := rig.check(waitRoot); !check.Open() || check.Looks != 3 {
			t.Fatalf("the check after a second read = %+v, want still look 3 open", check)
		}
		rig.stands(waitRoot, phase.Verifying, "testing")
		rig.report(waitRoot, 3, "pass", "the check passed in production", nil)
		rig.closedAs(record.CheckRecorded, 3)
		rig.read(waitRoot, passes)
		closedOnChecks(t, rig, waitRoot)
		rig.toldNoResult("once the look's pass and the read after it closed the issue", toldNotRun)
	})
	t.Run("a failed read after the close", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, claim.RoleTester)
		mergedRoot(t, rig)
		rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
		rig.report(waitRoot, 1, "pass", "the check passed in production", nil)
		rig.closedAs(record.CheckRecorded, 1)
		rig.toldNoResult("at the close")
		rig.failedRead(waitRoot, "Dispatch answered 503")
		if read := rig.newestRead(waitRoot); read.Failure == "" {
			t.Fatalf("the newest read = %+v, want the failed read after the close", read)
		}
		rig.toldNoResult("after a failed read after the close")
		rig.stands(waitRoot, phase.Verifying, "testing")
		missing := answerOf(waitRoot, nil, noResult("c-after", waitRootMerge))
		rig.read(waitRoot, missing)
		rig.toldNoResult("after the usable read that followed the failed one", toldRecordedNoPass)
		rig.failedRead(waitRoot, "Dispatch answered 503")
		rig.read(waitRoot, missing)
		rig.toldNoResult("after a failed read and a usable read after the notice", toldRecordedNoPass)
		rig.stands(waitRoot, phase.Verifying, "testing")
	})
}
