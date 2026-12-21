package workflow

import (
	"slices"
	"testing"
)

// c reviews a and waits for attestation at its merge gate; its row holds its reviewer's explicit
// pass, a person's request for changes on GitHub beside it, and fail evidence of a of this entry
// and join attempt, which the core wrote where the request made the report fail. a's work is on
// main (its own pull request merged) and a stands passed at the head the read named. The fail keeps
// the receipt of the return made for it (Attestation.ReturnedFor, naming the row's entry and join
// attempt; ReturnedKnown false for a row a release before 20261221115904 wrote).
//
//   - The receipt names this fail: the request joins c again for a fresh read of a's merged head
//     (TestLateMergedFailureStillRejoins).
//   - The receipt is empty: this fail returned nothing, the evidence is GitHub's own, and the
//     explicit pass stands — no rejoin (LEGION 2026-12-21).
//   - The receipt names another entry and attempt: a daemon of the release before wrote its own
//     report over the row and kept the receipt, which belongs to the fail it was of — no rejoin.
//   - The row keeps no record of a return (a release before wrote it, whose real returns left no
//     receipt): it reads by the rule of that release, where the fail evidence alone joins c again.
//
// The fault it catches is a request for changes read as a rejection on fail evidence alone, on the
// input's lifetime Pass, or on a receipt of another attempt that a rollback left behind.
func TestARequestJoinsTheAttesterAgainOnlyWhereItsFailedInputWentBack(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		for_  string
		known bool
		pass  int64
		want  bool
	}{
		{name: "the receipt names this fail", for_: returnKey(1, 1), known: true, want: true},
		{name: "control: the receipt is empty, the fail returned nothing", known: true},
		{name: "control: the receipt names another attempt, kept by a rollback", for_: returnKey(1, 0), known: true, pass: 1},
		{name: "a row of no record, written by the release before", want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := msCaseALate()
			a, _ := taskOf(s.Tasks, "a")
			a.Pass = tc.pass
			s.Tasks = putTask(s.Tasks, 0, a)
			s.Evidence[0].ReturnedFor, s.Evidence[0].ReturnedKnown = tc.for_, tc.known
			// c's reviewer reported its explicit pass at c1, which the row holds beside the request.
			s.Rows = []Row{{Task: "c", Place: 1, Role: Reviewer, Claim: "v", Commit: "c1", Verdict: VerdictPass,
				Record: "rec-rev", Version: 1, Session: "s-rev", Completed: 100,
				Decision: msDecision(DecisionChangesRequested, "c1")}}
			got, effects := Step(s, NewSettle(300))
			c, _ := taskOf(got.Tasks, "c")
			joined := slices.ContainsFunc(effects, func(e Effect) bool { return e.Kind == EffectJoin })
			if tc.want {
				if !joined || c.JoinAttempt != 2 {
					t.Fatalf("c after the settle = attempt %d wait %s, joined %t; want it joined again at attempt 2",
						c.JoinAttempt, c.Wait, joined)
				}
				return
			}
			if joined || c.JoinAttempt != 1 {
				t.Fatalf("c after the settle = attempt %d wait %s, joined %t; want no rejoin at attempt 1: "+
					"no return of this fail, so the evidence is GitHub's and the pass stands", c.JoinAttempt, c.Wait, joined)
			}
		})
	}
}
