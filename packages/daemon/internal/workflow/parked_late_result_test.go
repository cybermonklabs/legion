package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestALateResultThatCameWhileParkedOpensItsLookOnceTheIssueResumes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		verdict string
		reads   []dispatch.CheckBlock
	}{
		{name: "a failing result", verdict: "fail", reads: []dispatch.CheckBlock{failing("c-after", waitChildMerge)}},
		{name: "a passing result", verdict: "pass", reads: []dispatch.CheckBlock{passing("c-after", waitChildMerge)}},
		{name: "a passing result beside a check with no result", verdict: "pass",
			reads: []dispatch.CheckBlock{passing("c-after", waitChildMerge), noResult("c-live", waitChildMerge)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := parkedCheckRig(t)
			rig.lastLook(waitChild)
			rig.report(waitChild, 2, "pending", "the check is due after the bound", nil)
			if check := rig.check(waitChild); check.Open() || check.Outcome != record.CheckNotRun {
				t.Fatalf("the check of %s after its last look's pending = %+v, want it closed as not run", waitChild, check)
			}
			rig.controllerMoves("backlog", 2)
			rig.stands(waitChild, phase.Verifying, "backlog")
			rig.fact(intake.DispatchResultChanged{Key: waitChild, Seq: 50, ResultID: "result-late", Check: "c-after", Verdict: tc.verdict})
			looks := len(rig.lookStarts(waitChild))

			rig.controllerMoves("todo", 3)
			rig.stands(waitChild, phase.Verifying, "testing")
			if check := rig.check(waitChild); !check.Open() || !check.LookOpen || check.Looks != 3 || !check.Last || check.RelookSeq != 50 || check.LastWakeKind != wakeResult {
				t.Fatalf("the check of %s at its resume = %+v, want its last look 3 open, woken by the result at seq 50", waitChild, check)
			}
			rig.runQueuedRead(waitChild, answerOf(waitChild, nil, tc.reads...))
			if got := len(rig.lookStarts(waitChild)); got != looks+1 {
				t.Fatalf("look starts of %s after its resume and the resume's read = %d, want %d: the result that came while it was parked is owed one look, and the read opens no second",
					waitChild, got, looks+1)
			}
		})
	}
}

func TestALateResultWhileParkedBeforeTheChecksBoundOpensItsLookAtTheResume(t *testing.T) {
	t.Parallel()
	rig := parkedCheckRig(t)
	rig.controllerMoves("backlog", 2)
	rig.stands(waitChild, phase.Verifying, "backlog")
	closed, wake := rig.now, rig.now.Add(3*time.Hour)
	check := rig.check(waitChild)
	check.LookOpen, check.Last, check.ClosedAt, check.Outcome, check.WakeAt = false, true, &closed, record.CheckNotRun, &wake
	seedRecord(t, rig.pool, func(tx pgx.Tx) error { return record.NewStore().PutProductionCheck(t.Context(), tx, check) })
	rig.fact(intake.DispatchResultChanged{Key: waitChild, Seq: 50, ResultID: "result-late", Check: "c-after", Verdict: "fail"})
	if got := rig.check(waitChild); !got.Open() || got.LookOpen || got.RelookSeq != 50 || !rig.now.Before(got.BoundAt) || got.WakeAt == nil || !got.WakeAt.After(rig.now) {
		t.Fatalf("the check of %s after a result while parked = %+v, want it open with no look before its bound, its wake ahead, owed by seq 50", waitChild, got)
	}
	looks := len(rig.lookStarts(waitChild))
	rig.controllerMoves("todo", 3)
	rig.stands(waitChild, phase.Verifying, "testing")
	if got := rig.check(waitChild); !got.LookOpen || got.Looks != check.Looks+1 || !got.Last || got.LastWakeKind != wakeResult {
		t.Fatalf("the check of %s at its resume before its bound = %+v, want its last look %d open, woken by the result", waitChild, got, check.Looks+1)
	}
	if got := len(rig.lookStarts(waitChild)); got != looks+1 {
		t.Fatalf("look starts of %s at its resume before its bound = %d, want %d", waitChild, got, looks+1)
	}
}

func TestALastLookThatEndsWhileItsIssueIsParkedStartsAgainAtTheResume(t *testing.T) {
	t.Parallel()
	lookBound := func(rig *waitRig, check record.ProductionCheck) {
		rig.fact(intake.CheckLookEnded{Issue: waitChild, Look: check.Looks, Cause: "look bound", OpenedAt: check.OpenedAt})
	}
	for _, tc := range []struct {
		name   string
		result bool
		ends   func(rig *waitRig, check record.ProductionCheck)
	}{
		{name: "its look bound ends it", ends: lookBound},
		{name: "a result comes while it is open, then its look bound ends it", result: true, ends: lookBound},
		{name: "its checker reports pending", ends: func(rig *waitRig, check record.ProductionCheck) {
			rig.report(waitChild, check.Looks, "pending", "the requirement is still unobserved", nil)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := parkedCheckRig(t)
			rig.lastLook(waitChild)
			rig.controllerMoves("backlog", 2)
			rig.stands(waitChild, phase.Verifying, "backlog")
			if tc.result {
				rig.fact(intake.DispatchResultChanged{Key: waitChild, Seq: 50, ResultID: "result-late", Check: "c-after", Verdict: "fail"})
			}
			check := rig.check(waitChild)
			tc.ends(rig, check)
			if got := rig.check(waitChild); !got.Open() || got.LookOpen || got.Looks != check.Looks {
				t.Fatalf("the check of %s after its last look %d ended while parked = %+v, want it open with no look: the resume starts what is left", waitChild, check.Looks, got)
			}
			looks := len(rig.lookStarts(waitChild))
			rig.controllerMoves("todo", 3)
			rig.stands(waitChild, phase.Verifying, "testing")
			if got := rig.check(waitChild); !got.LookOpen || got.Looks != check.Looks+1 || !got.Last || got.LastWakeKind != check.LastWakeKind {
				t.Fatalf("the check of %s at its resume = %+v, want its last look %d open, woken as look %d was (%s)", waitChild, got, check.Looks+1, check.Looks, check.LastWakeKind)
			}
			if got := len(rig.lookStarts(waitChild)); got != looks+1 {
				t.Fatalf("look starts of %s at its resume = %d, want %d", waitChild, got, looks+1)
			}
		})
	}
}
