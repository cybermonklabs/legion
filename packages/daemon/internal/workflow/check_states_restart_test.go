package workflow

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A restart of the tester puts it to its testing again, and its earlier completion goes with it:
// the tester completed at headOne while k2 had no state, so the move waited, and the operator then
// restarted the tester. k2's state arriving after the restart is held and moves nothing, since no
// tester's completion stands in testing until the restarted tester completes; that completion
// then decides the move, which is the control.
func TestARestartOfTheTesterLeavesNoCompletionTheStatesDecideOn(t *testing.T) {
	t.Parallel()
	r := newStatesRig(t, phase.Testing)
	r.states(headOne, 1, ofSet(passOf("k1", "tester"), "k1", "k2"))
	r.complete(headOne, 1)
	r.waitsFor(headOne, "checks", "k2")
	result, err := intake.ApplyFact(context.Background(), r.pool, "api", "operator-restart",
		intake.RestartPhase{Issue: "LEGION-208", Role: claim.RoleTester}, r.engine, admissionStub{})
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply the operator's restart of the tester: %+v, %v", result.Refusal, err)
	}
	r.states(headOne, 2, ofSet(passOf("k2", "tester"), "k1", "k2"))
	assertPhase(t, r.pool, phase.Testing)
	if row := phaseRowOf(t, r.pool, claim.RoleTester); row.Completed() {
		t.Fatalf("the restarted tester's row reads completed (commit %q, record %q), want no completion until it completes again", row.HandoffCommit, row.HandoffRecord)
	}
	// The restarted tester writes its own record, as a phase's completion always names a new one.
	completed, err := intake.ApplyFact(context.Background(), r.pool, "api", "test-restarted", intake.HandoffComplete{
		Generation: 1, Issue: "LEGION-208", Role: claim.RoleTester, Claim: "test-claim", Summary: "Every check passes.",
		Commit: headOne, HandoffRecord: "test-2", HandoffVersion: 2, StatesSerial: new(int64(2)),
	}, r.engine, admissionStub{})
	if err != nil || completed.Refusal != nil {
		t.Fatalf("apply the restarted tester's completion: %+v, %v", completed.Refusal, err)
	}
	assertPhase(t, r.pool, phase.Reviewing)
}

// A tester whose claim fails after its completion named the head it tested holds nothing: the
// check states at that head decide the move, and nothing more of the tester is owed. The issue
// stays in testing with the completion standing, the architect is told in one worker-died and no
// held notice, and the state that arrives after the failure moves the issue on to reviewing on
// that same completion, with no tester started again. The controls are the testers that still owe
// their phase, one at its work and one whose completion named no head, whose failure holds the
// issue from testing as before, so the same state then moves nothing.
func TestATestersClaimFailingAfterItsCompletionHoldsNothing(t *testing.T) {
	t.Parallel()
	failed := intake.ClaimFailed{Issue: "LEGION-208", Role: claim.RoleTester, Reason: "the tester's process died and its relaunches ran out",
		Cause: supervise.CauseDied, Budgets: supervise.Budgets{Deaths: 3}, Limits: supervise.Limits{LaunchFailures: 3, PromptFailures: 3, PromptRetires: 2}}
	fail := func(r *statesRig) {
		r.t.Helper()
		if result, err := intake.ApplyFact(context.Background(), r.pool, "supervise", "tester-failed", failed, r.engine, admissionStub{}); err != nil || result.Refusal != nil {
			r.t.Fatalf("apply the tester's failed claim: %+v, %v", result.Refusal, err)
		}
	}

	t.Run("a completion that named its head", func(t *testing.T) {
		r := newStatesRig(t, phase.Testing)
		r.states(headOne, 1, ofSet(passOf("k1", "tester"), "k1", "k2"))
		r.complete(headOne, 1)
		r.waitsFor(headOne, "checks", "k2")
		fail(r)

		if got := storedIssue(t, r.pool, "LEGION-208"); got.Phase != phase.Testing || got.Hold != nil {
			t.Fatalf("after the tester's failed claim the issue stands in %s with hold %+v, want testing and no hold", got.Phase, got.Hold)
		}
		if row := phaseRowOf(t, r.pool, claim.RoleTester); row.HandoffCommit != headOne || row.HandoffRecord != "test-1" || row.StatesSerial == nil || *row.StatesSerial != 1 {
			t.Fatalf("the tester's row after its failed claim = commit %q, record %q, serial %s; want its completion at %s, test-1, serial 1",
				row.HandoffCommit, row.HandoffRecord, serialText(row.StatesSerial), headOne)
		}
		if held := noticesOfKind(t, r.pool, "LEGION-208", "held"); len(held) != 0 {
			t.Fatalf("held notices = %+v, want none", held)
		}
		if died := noticesOfKind(t, r.pool, "LEGION-208", "worker-died"); len(died) != 1 || died[0].Role != claim.RoleTester ||
			died[0].Phase != phase.Testing || died[0].Failure == nil {
			t.Fatalf("worker-died notices = %+v, want one of the tester in testing naming its failure", died)
		}

		r.states(headOne, 2, ofSet(passOf("k2", "tester"), "k1", "k2"))
		assertPhase(t, r.pool, phase.Reviewing)
		if starts := len(roleStartsOf(t, r.pool, "LEGION-208", claim.RoleTester)); starts != 0 {
			t.Fatalf("the tester was started %d times, want none: its completion decided the move", starts)
		}
		if starts := len(roleStartsOf(t, r.pool, "LEGION-208", claim.RoleReviewer)); starts != 1 {
			t.Fatalf("the move started the reviewer %d times, want once", starts)
		}
	})

	for _, tc := range []struct {
		name     string
		complete func(r *statesRig)
	}{
		{name: "a tester still at its work", complete: func(*statesRig) {}},
		{name: "a completion that named no head", complete: func(r *statesRig) { r.complete("", 1) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStatesRig(t, phase.Testing)
			r.states(headOne, 1, ofSet(passOf("k1", "tester"), "k1", "k2"))
			tc.complete(r)
			fail(r)

			if got := storedIssue(t, r.pool, "LEGION-208"); got.Phase != phase.Held || got.Hold == nil || got.Hold.From != phase.Testing {
				t.Fatalf("after the tester's failed claim the issue stands in %s with hold %+v, want held from testing", got.Phase, got.Hold)
			}
			if held := noticesOfKind(t, r.pool, "LEGION-208", "held"); len(held) != 1 || held[0].Role != claim.RoleTester || held[0].Phase != phase.Testing {
				t.Fatalf("held notices = %+v, want the one hold of the tester's testing", held)
			}
			r.states(headOne, 2, ofSet(passOf("k2", "tester"), "k1", "k2"))
			if got := storedIssue(t, r.pool, "LEGION-208"); got.Phase != phase.Held {
				t.Fatalf("after the state the held issue stands in %s, want still held: a held phase is no testing move", got.Phase)
			}
		})
	}
}
