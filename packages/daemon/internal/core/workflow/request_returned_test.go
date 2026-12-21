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
//   - a went back for that failure, which its fail keeps the receipt of (Attestation.Returned,
//     written by returnAttested with the return): the request joins c again for a fresh read of a's
//     merged head (TestLateMergedFailureStillRejoins).
//   - a went back for an earlier review of c and passed again before this one read it, so this
//     fail carries no receipt though a's Pass counts that earlier return: the request joins c
//     again for nothing, and no rejoin follows.
//   - a never went back: the evidence is GitHub's own, nothing changed to re-attest, and the
//     explicit pass stands — no rejoin (LEGION 2026-12-21).
//
// The fault it catches is a request for changes read as a rejection on fail evidence alone, or on
// the input's lifetime Pass, which joins an attester again over a round that returned nothing.
func TestARequestJoinsTheAttesterAgainOnlyWhereItsFailedInputWentBack(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		returned bool
		pass     int64
	}{
		{name: "a went back for this failure", returned: true},
		{name: "control: a went back for an earlier review", pass: 1},
		{name: "control: a never went back"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := msCaseALate()
			a, _ := taskOf(s.Tasks, "a")
			a.Pass = tc.pass
			s.Tasks = putTask(s.Tasks, 0, a)
			s.Evidence[0].Returned = tc.returned
			// c's reviewer reported its explicit pass at c1, which the row holds beside the request.
			s.Rows = []Row{{Task: "c", Place: 1, Role: Reviewer, Claim: "v", Commit: "c1", Verdict: VerdictPass,
				Record: "rec-rev", Version: 1, Session: "s-rev", Completed: 100,
				Decision: msDecision(DecisionChangesRequested, "c1")}}
			got, effects := Step(s, NewSettle(300))
			c, _ := taskOf(got.Tasks, "c")
			joined := slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectJoin })
			if tc.returned {
				if !joined || c.JoinAttempt != 2 {
					t.Fatalf("with a returned for this failure, c after the settle = attempt %d wait %s, joined %t; want it joined again at attempt 2",
						c.JoinAttempt, c.Wait, joined)
				}
				return
			}
			if joined || c.JoinAttempt != 1 {
				t.Fatalf("with no return of this failure, c after the settle = attempt %d wait %s, joined %t; want no rejoin at attempt 1: "+
					"the evidence is GitHub's and the pass stands", c.JoinAttempt, c.Wait, joined)
			}
		})
	}
}
