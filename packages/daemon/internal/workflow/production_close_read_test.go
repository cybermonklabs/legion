package workflow

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
)

const (
	toldRecordedNoPass = "The production check of LEGION-208 closed as recorded, at generation 3 and merge commit " + waitRootMerge +
		". These checks have no pass:\n- c-after (no, no_result)\nLEGION-208 stays open in verifying. Read what its close waits for in close-wait.md."
	toldNotRunNoPass = "The production check of LEGION-208 closed as not_run, at generation 3 and merge commit " + waitRootMerge +
		". These checks have no pass:\n- c-after (no, no_result)\nLEGION-208 stays open in verifying. Read what its close waits for in close-wait.md."
	toldNotRun = "The production check of LEGION-208 closed as not_run, at generation 3 and merge commit " + waitRootMerge +
		". LEGION-208 stays open in verifying. Read what its close waits for in close-wait.md."
)

func (r *waitRig) failedRead(issue, failure string) {
	r.t.Helper()
	r.now = r.now.Add(time.Minute)
	r.fact(intake.CloseChecksRead{Issue: issue, Generation: waitGeneration, ReadAt: r.now, Failure: failure})
}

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

func (r *waitRig) closedAs(outcome record.CheckOutcome, looks int) {
	r.t.Helper()
	if check := r.check(waitRoot); check.Open() || check.Outcome != outcome || check.Looks != looks {
		r.t.Fatalf("the production check = %+v, want it closed %s at look %d", check, outcome, looks)
	}
}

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

func (r *waitRig) enteredAgain(key string) {
	r.t.Helper()
	r.now = r.now.Add(time.Minute)
	issue := r.issue(key)
	stored, err := storedWaitOf(issue)
	if err != nil {
		r.t.Fatal(err)
	}
	stored.Entered = r.now
	if err := putStoredWait(&issue, stored); err != nil {
		r.t.Fatal(err)
	}
	seedRecord(r.t, r.pool, func(tx pgx.Tx) error { return recordtest.WriteIssue(r.t.Context(), tx, record.NewStore(), issue) })
}

func TestAOwedCloseDoesNotCrossAVerifyingEntry(t *testing.T) {
	t.Parallel()
	toldLegacyRecordedNoPass := "The production check of LEGION-208 closed as recorded, at generation 0 and merge commit " + waitRootMerge +
		". These checks have no pass:\n- c-after (no, no_result)\nLEGION-208 stays open in verifying. Read what its close waits for in close-wait.md."
	for _, tc := range []struct {
		name        string
		legacy      bool
		closesFirst bool
		told        []string
	}{
		{name: "a close before the later entry", closesFirst: true},
		{name: "a close of generation 0 before the later entry", legacy: true, closesFirst: true},
		{name: "a close after the later entry", told: []string{toldRecordedNoPass}},
		{name: "a close of generation 0 after the later entry", legacy: true, told: []string{toldLegacyRecordedNoPass}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, claim.RoleTester)
			mergedRoot(t, rig)
			rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
			if tc.legacy {
				check := rig.check(waitRoot)
				check.Generation, check.OpenedGeneration = 0, 0
				putProductionCheck(t, rig.pool, check)
			}
			if !tc.closesFirst {
				rig.enteredAgain(waitRoot)
			}
			rig.report(waitRoot, 1, "pass", "the check passed in production", nil)
			rig.closedAs(record.CheckRecorded, 1)
			rig.toldNoResult("at the close")
			if tc.closesFirst {
				rig.enteredAgain(waitRoot)
			}
			if closed, entered := *rig.check(waitRoot).ClosedAt, rig.stored(waitRoot).Entered; entered.After(closed) != tc.closesFirst {
				t.Fatalf("the later entry stands at %s and the close at %s, want the close before the entry: %t", entered, closed, tc.closesFirst)
			}
			rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
			rig.toldNoResult("after the first usable read after the later entry", tc.told...)
			rig.stands(waitRoot, phase.Verifying, "testing")
		})
	}
}

func (r *waitRig) relookOpen(at string) {
	r.t.Helper()
	if check := r.check(waitRoot); !check.Open() || !check.Last || !check.LookOpen || check.Looks != 3 || check.RelookSeq != 50 ||
		check.LastWakeKind != wakeResult {
		r.t.Fatalf("the production check %s = %+v, want its last look 3 open, woken by the result of seq 50", at, check)
	}
	if got := len(r.lookStarts(waitRoot)); got != 3 {
		r.t.Fatalf("look starts %s = %d, want three: the first, the bound's and the result's", at, got)
	}
}

func relookedBeforeRead(t *testing.T) *waitRig {
	t.Helper()
	rig := newWaitRig(t, claim.RoleTester)
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
	rig.lastLook(waitRoot)
	rig.ranOut(waitRoot, "close_read")
	rig.report(waitRoot, 2, "pending", "the requirement is still unobserved", nil)
	rig.closedAs(record.CheckNotRun, 2)
	rig.toldNoResult("at the close")
	rig.fact(intake.DispatchResultChanged{Key: waitRoot, Seq: 50, ResultID: "result-late", Check: "c-after", Verdict: "pass"})
	rig.relookOpen("after the result")
	rig.toldNoResult("after the result, before the read the close queued")
	if got := rig.rows(waitRoot, "close_read"); got != 1 {
		t.Fatalf("close_read rows after the result = %d, want the one the close queued", got)
	}
	return rig
}

func TestAResultRelookKeepsTheCloseJudgementOwed(t *testing.T) {
	t.Parallel()
	for _, fresh := range []struct {
		name        string
		block       dispatch.CheckBlock
		notRun      string
		relookClose []string
		closes      bool
	}{
		{name: "each check passes", block: passing("c-after", waitRootMerge), notRun: toldNotRun, relookClose: []string{toldNotRun}, closes: true},
		{name: "a check has no pass", block: noResult("c-after", waitRootMerge), notRun: toldNotRunNoPass,
			relookClose: []string{toldNotRunNoPass, toldRecordedNoPass}},
	} {
		t.Run("the read the close queued, in which "+fresh.name, func(t *testing.T) {
			t.Parallel()
			rig := relookedBeforeRead(t)
			answer := answerOf(waitRoot, nil, fresh.block)
			rig.read(waitRoot, answer)
			rig.toldNoResult("after the read the close queued", fresh.notRun)
			rig.relookOpen("after the read the close queued")
			rig.stands(waitRoot, phase.Verifying, "testing")
			rig.read(waitRoot, answer)
			rig.toldNoResult("after a second read while the look is open", fresh.notRun)
			rig.relookOpen("after a second read")
		})
		t.Run("the look's pass before a usable read, then a read in which "+fresh.name, func(t *testing.T) {
			t.Parallel()
			rig := relookedBeforeRead(t)
			rig.report(waitRoot, 3, "pass", "the check passed in production", nil)
			rig.closedAs(record.CheckRecorded, 3)
			rig.toldNoResult("at the close of the look the result opened")
			rig.read(waitRoot, answerOf(waitRoot, nil, fresh.block))
			rig.toldNoResult("after the first usable read after both closes", fresh.relookClose...)
			if fresh.closes {
				closedOnChecks(t, rig, waitRoot)
			} else {
				rig.stands(waitRoot, phase.Verifying, "testing")
			}
		})
	}
}
