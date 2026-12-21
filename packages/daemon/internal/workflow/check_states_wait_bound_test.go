package workflow

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// fireWaitBound applies row's bound through engine as the outbox does when it comes due: the fact
// the row names, under the event id the daemon's executor gives it (record.TestingWaitBoundEventID),
// so a second firing of one row applies nothing.
func (r *statesRig) fireWaitBound(engine *Engine, row testingRow[record.TestingWaitBound]) {
	r.t.Helper()
	applyFactOf(r.t, r.pool, engine, "outbox", record.TestingWaitBoundEventID("LEGION-208", row.id),
		intake.TestingWaitBound{Issue: "LEGION-208", Row: row.id, Wait: row.payload.TestingWait})
}

// fenceUnmetNotices is each phase-finished notice of the issue's tester that tells the architect
// the states through the serial did not arrive within the bound.
func (r *statesRig) fenceUnmetNotices() []record.Notice {
	r.t.Helper()
	var told []record.Notice
	for _, notice := range noticesOf(r.t, r.pool, "LEGION-208", "phase-finished") {
		if notice.Role == claim.RoleTester && notice.WaitsFor == coreworkflow.WaitsForFenceUnmet {
			told = append(told, notice)
		}
	}
	return told
}

// onlyBound fails unless the issue's outbox holds exactly one bound of a testing move's wait, and
// answers it.
func (r *statesRig) onlyBound() testingRow[record.TestingWaitBound] {
	r.t.Helper()
	bounds := r.waitBounds()
	if len(bounds) != 1 {
		r.t.Fatalf("the outbox holds %d bounds of the testing move's wait, want one: %+v", len(bounds), bounds)
	}
	return bounds[0]
}

// The tester reports naming test record test-1 with serial 3, and no state event of the issue
// ever arrives. The report waits for the fence and writes the bound, due testingWaitBound later,
// naming the record, the serial, the tested head and the report. At the bound the architect is
// told once, naming the record and the serial; the task stays in testing and nothing starts. The
// same row firing again tells nothing more.
func TestAnUnmetFenceTellsTheArchitectOnceAtItsBound(t *testing.T) {
	t.Parallel()
	r := newStatesRig(t, phase.Testing)
	r.complete(headOne, 3)
	r.waitsFor(headOne, coreworkflow.WaitsForFence)

	row := r.onlyBound()
	tester := r.testerRow()
	if want := r.engine.now().Add(testingWaitBound); !row.due.Equal(want) {
		t.Fatalf("the bound is due at %s, want %s, testingWaitBound after the report", row.due, want)
	}
	if b := row.payload; b.Record != "test-1" || b.Serial != 3 || b.Tested != headOne || b.Entry != tester.Entry || !b.CompletedAt.Equal(tester.CompletedAt) {
		t.Fatalf("the bound = %+v, want record test-1, serial 3, tested %s, entry %d, completed at %s", b, headOne, tester.Entry, tester.CompletedAt)
	}
	if told := r.fenceUnmetNotices(); len(told) != 0 {
		t.Fatalf("before its bound the architect was told %+v, want nothing yet", told)
	}

	r.fireWaitBound(r.engine, row)

	told := r.fenceUnmetNotices()
	if len(told) != 1 || told[0].Head != headOne || told[0].Phase != phase.Testing ||
		!strings.Contains(told[0].Reason, "test-1") || !strings.Contains(told[0].Reason, "serial 3") {
		t.Fatalf("at the bound the architect was told %+v, want one notice of the tester's testing at %s naming test-1 and serial 3", told, headOne)
	}
	assertPhase(t, r.pool, phase.Testing)
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleReviewer} {
		if starts := len(roleStartsOf(t, r.pool, "LEGION-208", role)); starts != 0 {
			t.Fatalf("the bound started the %s %d times, want none: nothing moves", role, starts)
		}
	}

	r.fireWaitBound(r.engine, row)
	if again := r.fenceUnmetNotices(); len(again) != 1 {
		t.Fatalf("after the same bound fired twice the architect was told %d times, want once", len(again))
	}
	// A second row of the same wait, under an event id of its own, tells nothing more either: the
	// bound is told once per report (workflow.ToldTestingBound).
	other := row
	other.id = row.id + 1000
	r.fireWaitBound(r.engine, other)
	if again := r.fenceUnmetNotices(); len(again) != 1 {
		t.Fatalf("after a second bound row of the same report the architect was told %d times, want once", len(again))
	}
}

// A state event that reaches the fence before the bound decides the move as it would have, and
// the bound then tells nothing of the fence: not where the states moved the task on, and not where
// they reached the fence but still wait for a check, where the bound tells of that wait instead. A
// report that decides at once writes no bound at all.
func TestTheStatesBeforeTheFenceBoundDecideAndTheBoundDoesNothing(t *testing.T) {
	t.Parallel()
	t.Run("the states move the task on", func(t *testing.T) {
		r := newStatesRig(t, phase.Testing)
		r.complete(headOne, 1)
		row := r.onlyBound()
		r.states(headOne, 1, ofSet(passOf("k1", "tester"), "k1"))
		assertPhase(t, r.pool, phase.Reviewing)

		r.fireWaitBound(r.engine, row)

		assertPhase(t, r.pool, phase.Reviewing)
		if told := r.fenceUnmetNotices(); len(told) != 0 {
			t.Fatalf("the bound after the states decided told %+v, want nothing", told)
		}
	})
	t.Run("the fence is reached and a check still waits", func(t *testing.T) {
		r := newStatesRig(t, phase.Testing)
		r.complete(headOne, 1)
		row := r.onlyBound()
		r.states(headOne, 1, ofSet(passOf("k1", "tester"), "k1", "k2"))
		assertPhase(t, r.pool, phase.Testing)

		r.fireWaitBound(r.engine, row)

		assertPhase(t, r.pool, phase.Testing)
		if told := r.fenceUnmetNotices(); len(told) != 0 {
			t.Fatalf("the bound of a reached fence told %+v, want nothing of the fence: the move waits for k2's state, not for the fence", told)
		}
		notices := noticesOf(t, r.pool, "LEGION-208", "phase-finished")
		if len(notices) != 2 || notices[1].WaitsFor != coreworkflow.WaitsForChecks || len(notices[1].Waiting) != 1 || notices[1].Waiting[0] != "k2" ||
			!strings.Contains(notices[1].Reason, "at the bound of its wait") {
			t.Fatalf("the phase-finished notices = %+v, want the report's and the bound's of the wait for k2", notices)
		}
	})
	t.Run("a completion that decides at once writes no bound", func(t *testing.T) {
		r := newStatesRig(t, phase.Testing)
		r.states(headOne, 1, ofSet(passOf("k1", "tester"), "k1", "k2"), ofSet(passOf("k2", "tester"), "k1", "k2"))
		r.complete(headOne, 2)
		assertPhase(t, r.pool, phase.Reviewing)
		if bounds := r.waitBounds(); len(bounds) != 0 {
			t.Fatalf("a report the states decided at once wrote the bounds %+v, want none", bounds)
		}
	})
}

// A state event that reaches the fence after the bound told the architect decides the move as
// usual: here a failing check, which sends the work back to the implementer.
func TestTheStatesAfterTheFenceBoundStillDecide(t *testing.T) {
	t.Parallel()
	r := newStatesRig(t, phase.Testing)
	r.complete(headOne, 1)
	r.fireWaitBound(r.engine, r.onlyBound())
	if told := r.fenceUnmetNotices(); len(told) != 1 {
		t.Fatalf("at the bound the architect was told %d times, want once", len(told))
	}

	r.states(headOne, 1, ofSet(stateOf("k1", "no", "fail"), "k1"))

	assertPhase(t, r.pool, phase.Implementing)
	if starts := len(roleStartsOf(t, r.pool, "LEGION-208", claim.RoleImplementer)); starts != 1 {
		t.Fatalf("the failing state after the bound started the implementer %d times, want once", starts)
	}
}

// The bound is a row of the outbox, so a daemon that stops before it comes due leaves it for the
// next one: an engine that took no part in the report reads the row back, applies its bound once,
// and the architect is told once.
func TestTheFenceBoundOutlivesARestart(t *testing.T) {
	t.Parallel()
	r := newStatesRig(t, phase.Testing)
	r.complete(headOne, 2)
	row := r.onlyBound()

	next := testEngine(config.DesignGateRootIssues, nil)
	r.fireWaitBound(next, row)
	r.fireWaitBound(next, row)

	if told := r.fenceUnmetNotices(); len(told) != 1 || !strings.Contains(told[0].Reason, "serial 2") {
		t.Fatalf("the next daemon's bound told %+v, want one notice naming serial 2", told)
	}
	assertPhase(t, r.pool, phase.Testing)
}

// A later report of the tester leaves the bound an earlier one wrote doing nothing. The tester
// reports naming test-1 with serial 3, the operator restarts it, and it reports again naming test-2
// with serial 5; no state event arrives. The first report's bound then tells nothing, though the
// states through its serial never came. The control is the second report's own bound, which tells
// the architect once, naming test-2 and serial 5.
func TestALaterCompletionLeavesTheEarlierFenceBoundDoingNothing(t *testing.T) {
	t.Parallel()
	r := newStatesRig(t, phase.Testing)
	r.complete(headOne, 3)
	first := r.onlyBound()
	r.apply("api", "operator-restart", intake.RestartPhase{Issue: "LEGION-208", Role: claim.RoleTester})
	r.apply("api", "test-restarted", intake.HandoffComplete{
		Generation: 1, Issue: "LEGION-208", Role: claim.RoleTester, Claim: r.tester, Summary: "Every check passes.", Verdict: "pass",
		Commit: headOne, HandoffRecord: "test-2", HandoffVersion: 2, StatesSerial: new(int64(5)),
	})
	bounds := r.waitBounds()
	at := slices.IndexFunc(bounds, func(row testingRow[record.TestingWaitBound]) bool { return row.payload.Record == "test-2" })
	if at < 0 {
		t.Fatalf("the outbox holds the bounds %+v, want one of the report naming test-2", bounds)
	}
	second := bounds[at]

	r.fireWaitBound(r.engine, first)
	if told := r.fenceUnmetNotices(); len(told) != 0 {
		t.Fatalf("the bound of the report a later one replaced told %+v, want nothing", told)
	}

	r.fireWaitBound(r.engine, second)
	if told := r.fenceUnmetNotices(); len(told) != 1 || !strings.Contains(told[0].Reason, "test-2") || !strings.Contains(told[0].Reason, "serial 5") {
		t.Fatalf("the later report's bound told %+v, want one notice naming test-2 and serial 5", told)
	}
	assertPhase(t, r.pool, phase.Testing)
}
