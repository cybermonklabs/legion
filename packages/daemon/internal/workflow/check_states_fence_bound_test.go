package workflow

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// fenceBounds is each bound of the wait for the check states (record.TestingFenceBound) that
// rig's issue's outbox holds, with its row's id and due time.
func (r *statesRig) fenceBounds() []fenceBoundRow {
	r.t.Helper()
	var bounds []fenceBoundRow
	for _, row := range issueOutboxOf(r.t, r.pool, "LEGION-208", string(record.OutboxKindTestingFenceBound)) {
		payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row.id, Kind: record.OutboxKindTestingFenceBound, Issue: "LEGION-208", Payload: row.payload})
		if err != nil {
			r.t.Fatalf("decode the bound of the wait for the check states: %v", err)
		}
		bound, ok := payload.(record.TestingFenceBound)
		if !ok {
			r.t.Fatalf("the bound row decodes as %#v, want a record.TestingFenceBound", payload)
		}
		bounds = append(bounds, fenceBoundRow{id: row.id, due: row.nextAt.UTC().String(), bound: bound})
	}
	return bounds
}

type fenceBoundRow struct {
	id    int64
	due   string
	bound record.TestingFenceBound
}

// fireFenceBound applies row's bound through engine as the outbox does when it comes due: the fact
// the row names, under the event id the daemon's executor gives it, so a second firing of one row
// applies nothing.
func (r *statesRig) fireFenceBound(engine *Engine, row fenceBoundRow) {
	r.t.Helper()
	fact := intake.TestingFenceUnmet{Issue: "LEGION-208", Task: row.bound.Task, Record: row.bound.Record, Tested: row.bound.Tested,
		Serial: row.bound.Serial, Entry: row.bound.Entry, CompletedAt: row.bound.CompletedAt}
	if result, err := intake.ApplyFact(r.t.Context(), r.pool, "outbox", fmt.Sprintf("testing-fence-unmet:LEGION-208:%d", row.id), fact, engine,
		admissionStub{}); err != nil || result.Refusal != nil {
		r.t.Fatalf("apply the bound of row %d: %+v, %v", row.id, result.Refusal, err)
	}
}

// fenceUnmetNotices is each phase-finished notice of the issue's tester that tells the architect
// the states through the serial did not arrive within the bound.
func (r *statesRig) fenceUnmetNotices() []record.Notice {
	r.t.Helper()
	var told []record.Notice
	for _, notice := range noticesOf(r.t, r.pool, "LEGION-208", "phase-finished") {
		if notice.Role == claim.RoleTester && notice.WaitsFor == waitsForFenceUnmet {
			told = append(told, notice)
		}
	}
	return told
}

// onlyBound fails unless the issue's outbox holds exactly one bound of the wait for the check
// states, and answers it.
func (r *statesRig) onlyBound() fenceBoundRow {
	r.t.Helper()
	bounds := r.fenceBounds()
	if len(bounds) != 1 {
		r.t.Fatalf("the outbox holds %d bounds of the wait for the check states, want one: %+v", len(bounds), bounds)
	}
	return bounds[0]
}

// The tester completes naming test record test-1 with serial 3, and no state event of the issue
// ever arrives. The completion waits for the fence and writes the bound, due testingFenceWait
// later, naming the record, the serial, the tested head and the completion. At the bound the
// architect is told once, naming the record and the serial; the task stays in testing and nothing
// starts. The same row firing again tells nothing more.
func TestAnUnmetFenceTellsTheArchitectOnceAtItsBound(t *testing.T) {
	t.Parallel()
	r := newStatesRig(t, phase.Testing)
	r.complete(headOne, 3)
	r.waitsFor(headOne, waitsForFence)

	row := r.onlyBound()
	tester := r.testerRow()
	if want := r.engine.now().Add(testingFenceWait).UTC().String(); row.due != want {
		t.Fatalf("the bound is due at %s, want %s, testingFenceWait after the completion", row.due, want)
	}
	if b := row.bound; b.Record != "test-1" || b.Serial != 3 || b.Tested != headOne || b.Entry != tester.Entry || !b.CompletedAt.Equal(tester.CompletedAt) {
		t.Fatalf("the bound = %+v, want record test-1, serial 3, tested %s, entry %d, completed at %s", b, headOne, tester.Entry, tester.CompletedAt)
	}
	if told := r.fenceUnmetNotices(); len(told) != 0 {
		t.Fatalf("before its bound the architect was told %+v, want nothing yet", told)
	}

	r.fireFenceBound(r.engine, row)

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

	r.fireFenceBound(r.engine, row)
	if again := r.fenceUnmetNotices(); len(again) != 1 {
		t.Fatalf("after the same bound fired twice the architect was told %d times, want once", len(again))
	}
}

// A state event that reaches the fence before the bound decides the move as it would have, and
// the bound then does nothing: not where the states moved the task on, and not where they reached
// the fence but still wait for a check. A completion whose fence is reached when it is taken writes
// no bound at all.
func TestTheStatesBeforeTheFenceBoundDecideAndTheBoundDoesNothing(t *testing.T) {
	t.Parallel()
	t.Run("the states move the task on", func(t *testing.T) {
		r := newStatesRig(t, phase.Testing)
		r.complete(headOne, 1)
		row := r.onlyBound()
		r.states(headOne, 1, ofSet(passOf("k1", "tester"), "k1"))
		assertPhase(t, r.pool, phase.Reviewing)

		r.fireFenceBound(r.engine, row)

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

		r.fireFenceBound(r.engine, row)

		assertPhase(t, r.pool, phase.Testing)
		if told := r.fenceUnmetNotices(); len(told) != 0 {
			t.Fatalf("the bound of a reached fence told %+v, want nothing: the move waits for k2's state, not for the fence", told)
		}
	})
	t.Run("a completion that reaches the fence writes no bound", func(t *testing.T) {
		r := newStatesRig(t, phase.Testing)
		r.states(headOne, 1, ofSet(passOf("k1", "tester"), "k1", "k2"))
		r.complete(headOne, 1)
		if bounds := r.fenceBounds(); len(bounds) != 0 {
			t.Fatalf("a completion whose fence was reached wrote the bounds %+v, want none", bounds)
		}
	})
}

// A state event that reaches the fence after the bound told the architect decides the move as
// usual: here a failing check, which sends the work back to the implementer.
func TestTheStatesAfterTheFenceBoundStillDecide(t *testing.T) {
	t.Parallel()
	r := newStatesRig(t, phase.Testing)
	r.complete(headOne, 1)
	r.fireFenceBound(r.engine, r.onlyBound())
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
// next one: an engine that took no part in the completion reads the row back, applies its bound
// once, and the architect is told once.
func TestTheFenceBoundOutlivesARestart(t *testing.T) {
	t.Parallel()
	r := newStatesRig(t, phase.Testing)
	r.complete(headOne, 2)
	row := r.onlyBound()

	next := testEngine(config.DesignGateRootIssues, nil)
	r.fireFenceBound(next, row)
	r.fireFenceBound(next, row)

	if told := r.fenceUnmetNotices(); len(told) != 1 || !strings.Contains(told[0].Reason, "serial 2") {
		t.Fatalf("the next daemon's bound told %+v, want one notice naming serial 2", told)
	}
	assertPhase(t, r.pool, phase.Testing)
}

// A later completion of the tester leaves the bound an earlier one wrote doing nothing. The tester
// completes naming test-1 with serial 3, the operator restarts it, and it completes again naming
// test-2 with serial 5; no state event arrives. The first completion's bound then tells nothing,
// though the states through its serial never came. The control is the second completion's own
// bound, which tells the architect once, naming test-2 and serial 5.
func TestALaterCompletionLeavesTheEarlierFenceBoundDoingNothing(t *testing.T) {
	t.Parallel()
	r := newStatesRig(t, phase.Testing)
	r.complete(headOne, 3)
	first := r.onlyBound()
	if result, err := intake.ApplyFact(t.Context(), r.pool, "api", "operator-restart", intake.RestartPhase{Issue: "LEGION-208", Role: claim.RoleTester},
		r.engine, admissionStub{}); err != nil || result.Refusal != nil {
		t.Fatalf("apply the operator's restart of the tester: %+v, %v", result.Refusal, err)
	}
	if result, err := intake.ApplyFact(t.Context(), r.pool, "api", "test-restarted", intake.HandoffComplete{
		Generation: 1, Issue: "LEGION-208", Role: claim.RoleTester, Claim: r.tester, Summary: "Every check passes.",
		Commit: headOne, HandoffRecord: "test-2", HandoffVersion: 2, StatesSerial: new(int64(5)),
	}, r.engine, admissionStub{}); err != nil || result.Refusal != nil {
		t.Fatalf("apply the restarted tester's completion: %+v, %v", result.Refusal, err)
	}
	at := slices.IndexFunc(r.fenceBounds(), func(row fenceBoundRow) bool { return row.bound.Record == "test-2" })
	if at < 0 {
		t.Fatalf("the outbox holds the bounds %+v, want one of the completion naming test-2", r.fenceBounds())
	}
	second := r.fenceBounds()[at]

	r.fireFenceBound(r.engine, first)
	if told := r.fenceUnmetNotices(); len(told) != 0 {
		t.Fatalf("the bound of the completion a later one replaced told %+v, want nothing", told)
	}

	r.fireFenceBound(r.engine, second)
	if told := r.fenceUnmetNotices(); len(told) != 1 || !strings.Contains(told[0].Reason, "test-2") || !strings.Contains(told[0].Reason, "serial 5") {
		t.Fatalf("the later completion's bound told %+v, want one notice naming test-2 and serial 5", told)
	}
	assertPhase(t, r.pool, phase.Testing)
}

// At a joint step of the tester and the reviewer, the tester completes naming test record test-1
// with serial 1, no state event of the issue arrives, and the reviewer approves the tested head.
// The completion writes the bound. At the bound the architect is told once, naming the record and
// the serial, and the join stands as it stood: in testing, the reviewer's report taken and the
// tester's not, no worker started and no acceptance told. The same bound firing again tells
// nothing more. The state event of serial 1 that then arrives decides the tester's part as usual,
// and with the reviewer's approval the join moves on to the owner's acceptance.
func TestAnUnmetFenceAtAJointStepTellsTheArchitectOnceAndMovesNothing(t *testing.T) {
	t.Parallel()
	pool, engine, root := joinRoot(t)
	r := &statesRig{t: t, pool: pool, engine: engine}
	implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
	applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Generation: 1, Issue: root.Key, Role: claim.RoleTester,
		Claim: claim.Token(treeRoleToken(t, root.Key, claim.RoleTester)), Commit: headOne, Summary: "tested",
		HandoffRecord: "test-1", HandoffVersion: 1, StatesSerial: new(int64(1))})
	reviewerDecides(t, pool, engine, "approved", headOne, "read the head")
	stands := func(after string) {
		t.Helper()
		if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Testing {
			t.Fatalf("after %s %s stands in %s, want testing", after, root.Key, got.Phase)
		}
		if reported := taskOf(t, pool, engine, root.Key).JoinReported; !slices.Equal(reported, []int{4}) {
			t.Fatalf("after %s the join took the reports of steps %v, want the reviewer's alone, step 4", after, reported)
		}
		if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 0 {
			t.Fatalf("after %s the implementer started: %+v", after, starts)
		}
		if notices := noticesOf(t, pool, root.Key, record.OwnerStepNotice); len(notices) != 0 {
			t.Fatalf("after %s the acceptance was told: %+v", after, notices)
		}
	}
	stands("the reviewer's approval")
	row := r.onlyBound()
	if b := row.bound; b.Record != "test-1" || b.Serial != 1 || b.Tested != headOne {
		t.Fatalf("the joint step's bound = %+v, want record test-1, serial 1, tested %s", b, headOne)
	}
	if told := r.fenceUnmetNotices(); len(told) != 0 {
		t.Fatalf("before its bound the architect was told %+v, want nothing yet", told)
	}

	r.fireFenceBound(engine, row)

	told := r.fenceUnmetNotices()
	if len(told) != 1 || told[0].Head != headOne || told[0].Phase != phase.Testing ||
		!strings.Contains(told[0].Reason, "test-1") || !strings.Contains(told[0].Reason, "serial 1") {
		t.Fatalf("at the bound the architect was told %+v, want one notice of the tester's testing at %s naming test-1 and serial 1", told, headOne)
	}
	stands("the bound")
	r.fireFenceBound(engine, row)
	if again := r.fenceUnmetNotices(); len(again) != 1 {
		t.Fatalf("after the same bound fired twice the architect was told %d times, want once", len(again))
	}

	testedAs(t, pool, engine, root.Key, headOne, true)

	if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Accepting {
		t.Fatalf("after the state event of serial 1 %s stands in %s, want accepting", root.Key, got.Phase)
	}
	if notices := noticesOf(t, pool, root.Key, record.OwnerStepNotice); len(notices) != 1 {
		t.Fatalf("the owner-step notices = %+v, want one: the acceptance's start", notices)
	}
}
