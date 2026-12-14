package workflow

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// The tests of the close-wait-no-result notice of a production check's close: it is judged from
// the first usable read made after the close, by the read's own time (ReadAt) and not by the time
// the daemon applied it, and it is sent once, naming the close's outcome, generation and merge
// commit and each check with no pass. Each drives the waitRig of close_wait_test.go with the
// tester as the project's production check.

// cAfterNoPass is c-after with no result, as a close-wait-no-result notice names a check without a
// pass.
var cAfterNoPass = []texts.CheckAnswer{{Check: "c-after", Answer: dispatch.PassStandsNo, Reason: dispatch.PassStandsReasonNoResult}}

// The notice of a close recorded and of a close not_run with c-after still without a pass, and of
// a close not_run with every check passing.
var (
	toldRecordedNoPass = noResultNotice(record.CheckRecorded, waitGeneration, cAfterNoPass)
	toldNotRunNoPass   = noResultNotice(record.CheckNotRun, waitGeneration, cAfterNoPass)
	toldNotRun         = noResultNotice(record.CheckNotRun, waitGeneration, nil)
)

// noResultNotice is the root's close-wait-no-result notice of its production check's close as
// outcome, at generation and the root's merge commit, naming noPass, each check without a pass.
// That the root stays open in verifying, and what its close waits for, are the architect's prompt's
// and close-wait.md's.
func noResultNotice(outcome record.CheckOutcome, generation uint64, noPass []texts.CheckAnswer) record.Notice {
	return record.Notice{Kind: texts.CloseWaitNoResult, Issue: waitRoot, Outcome: string(outcome), Generation: generation,
		MergeCommit: waitRootMerge, NoPass: noPass}
}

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
// each told to the owning architect: a notice of the root, of a kind whose one reader is the
// architect. No want is none. at says when the test reads them.
func (r *waitRig) toldNoResult(at string, want ...record.Notice) {
	r.t.Helper()
	if entry, ok := texts.Lookup(texts.CloseWaitNoResult); !ok || entry.Form != texts.Notice || !slices.Equal(entry.Readers, []claim.Role{claim.RoleArchitect}) {
		r.t.Fatalf("the list holds %+v for %s, want a notice whose reader is the architect", entry, texts.CloseWaitNoResult)
	}
	notices := noticesOfKind(r.t, r.pool, waitRoot, texts.CloseWaitNoResult)
	if !slices.EqualFunc(notices, want, func(got, want record.Notice) bool { return reflect.DeepEqual(got, want) }) {
		r.t.Fatalf("close-wait-no-result notices %s = %s, want %s", at, noResultFacts(notices), noResultFacts(want))
	}
}

// noResultFacts is the fields of each close-wait-no-result notice of notices.
func noResultFacts(notices []record.Notice) string {
	facts := make([]string, 0, len(notices))
	for _, n := range notices {
		facts = append(facts, fmt.Sprintf("{issue %s role %q outcome %s generation %d merge_commit %s no_pass %+v reason %q}",
			n.Issue, n.Role, n.Outcome, n.Generation, n.MergeCommit, n.NoPass, n.Reason))
	}
	return "[" + strings.Join(facts, " ") + "]"
}

// closedAs fails the test unless the root's production check is closed with outcome at look looks.
func (r *waitRig) closedAs(outcome record.CheckOutcome, looks int) {
	r.t.Helper()
	if check := r.check(waitRoot); check.Open() || check.Outcome != outcome || check.Looks != looks {
		r.t.Fatalf("the production check = %+v, want it closed %s at look %d", check, outcome, looks)
	}
}

// closedBetweenReads is a rig in which the check closes between two reads: the stored read shows
// c-after with no result, the pass is recorded in Dispatch, whose event asks for a read, and that
// read has been claimed and is still in flight when the tester reports the pass, which closes the
// check recorded. The close tells nobody and queues the read that judges it, due now.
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
// and the issue still closes. The stored read is older than the pass, so the close tells nobody
// and waits for the read it queued, and that read, in which each check passes, closes the issue
// with no notice. A read made at or before the close, which the daemon applies after the close
// and ahead of the read the close queued, decides nothing: it tells nobody and leaves the
// judgement owed. The read made after the close then judges it: it closes the issue with no
// notice where each check passes, and tells the owning architect once where c-after still has no
// pass.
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
			told  []record.Notice
		}{
			{name: "each check passes", block: passing("c-after", waitRootMerge)},
			{name: "a check has no pass", block: noResult("c-after", waitRootMerge), told: []record.Notice{toldRecordedNoPass}},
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

// The notice a fresh read judges reaches the owning architect once. The first usable read made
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

// enteredAgain writes a later entry of key into verifying, a minute after the clock stood, into its
// stored wait (record.StoredWait.Entered, as enterWait and endChange write it), at the generation
// key stands at, with each production check of key left as the store holds it.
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
	seedRecord(r.t, r.pool, func(tx pgx.Tx) error { return record.NewStore().PutIssue(r.t.Context(), tx, issue) })
}

// A production check's close owes its close-wait-no-result judgement only within the entry into
// verifying that it closed in. A close whose judgement is still owed when the issue enters
// verifying again, at the same generation, tells nobody at the first usable read after that later
// entry, though the read shows a check with no pass. A close after the later entry still tells the
// owning architect once at that read. The entry decides, not the check's generation: a check of
// generation 0, as an older binary opened it, is judged by the same rule.
func TestAOwedCloseDoesNotCrossAVerifyingEntry(t *testing.T) {
	t.Parallel()
	toldLegacyRecordedNoPass := noResultNotice(record.CheckRecorded, 0, cAfterNoPass)
	for _, tc := range []struct {
		name        string
		legacy      bool
		closesFirst bool
		told        []record.Notice
	}{
		{name: "a close before the later entry", closesFirst: true},
		{name: "a close of generation 0 before the later entry", legacy: true, closesFirst: true},
		{name: "a close after the later entry", told: []record.Notice{toldRecordedNoPass}},
		{name: "a close of generation 0 after the later entry", legacy: true, told: []record.Notice{toldLegacyRecordedNoPass}},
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

// relookOpen fails the test unless the root's production check stands open at its last look 3,
// woken by the result of seq 50 (lookAfterNotRun), with no look started after that one. at says
// when the test reads it.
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

// relookedBeforeRead is a rig whose production check closed not_run with the stored read showing
// c-after with no result, and in which a result for c-after, recorded before the read that close
// queued has run, opened one more look (lookAfterNotRun). Nobody is told yet, and the close's read
// is the one read that waits.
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

// A result that opens one more look after a not_run close (lookAfterNotRun), before the read that
// close queued, leaves the close's judgement owed. That read tells the owning architect once, with
// the not_run close's notice, and leaves the look the result opened as it stands, and a second read
// tells nobody again. Where that look closes with a pass before a usable read, its close owes a
// judgement of its own beside the not_run close's, and the read after both judges each, in the
// order they closed: the not_run close's notice, then the recorded close's where a check has no
// pass. A read in which each check passes then closes the issue.
func TestAResultRelookKeepsTheCloseJudgementOwed(t *testing.T) {
	t.Parallel()
	for _, fresh := range []struct {
		name        string
		block       dispatch.CheckBlock
		notRun      record.Notice
		relookClose []record.Notice
		closes      bool
	}{
		{name: "each check passes", block: passing("c-after", waitRootMerge), notRun: toldNotRun, relookClose: []record.Notice{toldNotRun}, closes: true},
		{name: "a check has no pass", block: noResult("c-after", waitRootMerge), notRun: toldNotRunNoPass,
			relookClose: []record.Notice{toldNotRunNoPass, toldRecordedNoPass}},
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
