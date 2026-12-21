package workflow

import (
	"slices"
	"testing"
)

// c reviews a and waits for attestation at its merge gate; its row holds its reviewer's explicit
// pass, a person's request for changes on GitHub beside it, and fail evidence of a of this entry
// and join attempt, which the core wrote where the request made the report fail. a's work is on
// main (its own pull request merged) and a stands passed at the head the read named.
//
//   - a went back for that failure and passed again, which its Pass counts (returnedFailure): the
//     request joins c again for a fresh read of a's merged head
//     (TestLateMergedFailureStillRejoins).
//   - a never went back: the evidence is GitHub's own and no input changed, so there is nothing to
//     re-attest, and the explicit pass stands — no rejoin (LEGION 2026-12-21).
//
// The fault it catches is a request for changes read as a rejection on fail evidence alone, which
// joins an attester again over a round that returned nothing.
func TestARequestJoinsTheAttesterAgainOnlyWhereItsFailedInputWentBack(t *testing.T) {
	t.Parallel()
	for _, returned := range []bool{true, false} {
		name := "a went back for the failure"
		if !returned {
			name = "control: a never went back"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := msCaseALate()
			if !returned {
				a, _ := taskOf(s.Tasks, "a")
				a.Pass = 0
				s.Tasks = putTask(s.Tasks, 0, a)
			}
			// c's reviewer reported its explicit pass at c1, which the row holds beside the request.
			row := Row{Task: "c", Place: 1, Role: Reviewer, Claim: "v", Commit: "c1", Verdict: VerdictPass,
				Record: "rec-rev", Version: 1, Session: "s-rev", Completed: 100,
				Decision: msDecision(DecisionChangesRequested, "c1")}
			s.Rows = []Row{row}
			got, effects := Step(s, NewSettle(300))
			c := taskIn(t, got, "c")
			joined := slices.Contains(effectKinds(effects), EffectJoin)
			if returned {
				if !joined || c.JoinAttempt != 2 {
					t.Fatalf("with a returned, c after the settle = %+v, joined %t; want it joined again at attempt 2", c, joined)
				}
				return
			}
			if joined || c.JoinAttempt != 1 {
				t.Fatalf("with a never returned, c after the settle = %+v, joined %t; want no rejoin at attempt 1: the evidence is GitHub's and the pass stands",
					c, joined)
			}
		})
	}
}
