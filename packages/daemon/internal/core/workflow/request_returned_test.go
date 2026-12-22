package workflow

import (
	"slices"
	"testing"
)

// c reviews a and waits for attestation at its merge gate; its row holds its reviewer's explicit
// pass, a person's request for changes on GitHub beside it, and fail evidence of a of this entry
// and join attempt, which the core wrote where the request made the report fail. a's work is on
// main (its own pull request merged) and a stands passed at the head the read named. The fail keeps
// the receipt of what the return of it did (Attestation.ReturnedFor), under the identity of the
// fail it answers: the row's entry and join attempt, whether a return was made, and a's gap as the
// receipt's writer left it (Task.PassGap: Pass less the record's shadow, which this release raises
// with every Pass it writes), read against a's gap now.
//
//   - The receipt answers this fail and a's gap, a return was made: the request joins c again for a
//     fresh read of a's merged head (TestLateMergedFailureStillRejoins).
//   - The receipt answers this fail and a's gap, no return was made: the evidence is GitHub's own,
//     and the explicit pass stands — no rejoin (LEGION 2026-12-21).
//   - The same, after a's Pass rose with its gap standing: a return of this release, another
//     attester's or a restart's, raised Pass and the shadow together, which says nothing of this
//     fail, and the receipt stands — no rejoin.
//   - The receipt says no return was made, but a's gap has moved since: a daemon of the release
//     before returned a through this same row, which it never rewrites, raising Pass alone
//     (8ce98428 workflow/attestation.go:325, counted at 8ce98428 workflow/review.go:2229). Nothing
//     is known of this fail, so it reads by the rule of that release and joins c again.
//   - The receipt answers another fail, either way: a daemon of the release before wrote its own
//     entry, attempt and report over the row and kept the receipt, which answers the fail it was
//     of. It reads by the rule of that release too.
//   - The row keeps no record of a return (a release before wrote it, whose real returns left no
//     receipt): it reads by the rule of that release too.
//
// The fault it catches is a request for changes read as a rejection on fail evidence alone, on the
// input's lifetime Pass, or on an answer that a rollback left behind, whose fail or return is not
// this one.
func TestARequestJoinsTheAttesterAgainOnlyWhereItsFailedInputWentBack(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		for_  string
		known bool
		pass  int64
		gap   int64
		want  bool
	}{
		{name: "the receipt answers this fail and a's gap, a return was made", for_: receiptKey(1, 1, true, 0), known: true, pass: 1, want: true},
		{name: "control: the receipt answers this fail and a's gap, no return was made", for_: receiptKey(1, 1, false, 0), known: true},
		{name: "control: no return was made, and a return of this release raised a's Pass with its gap", for_: receiptKey(1, 1, false, 0),
			known: true, pass: 2},
		{name: "no return was made, but a return of the release before moved a's gap since", for_: receiptKey(1, 1, false, 0), known: true,
			pass: 1, gap: 1, want: true},
		{name: "a receipt of another fail a rollback left behind, no return", for_: receiptKey(1, 0, false, 0), known: true, pass: 1, want: true},
		{name: "a receipt of another fail a rollback left behind, a return", for_: receiptKey(1, 0, true, 0), known: true, pass: 1, want: true},
		{name: "a row of no record, written by the release before", want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := msCaseALate()
			a, _ := taskOf(s.Tasks, "a")
			a.Pass, a.PassGap = tc.pass, tc.gap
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

// The Lean case markReturned_unsorted uses the same rows and expected receipt.
func TestMarkReturnedUpdatesFirstMatchInUnsortedEvidence(t *testing.T) {
	t.Parallel()
	fail := Attestation{Task: "a", Attester: "m", Position: 1, Entry: 1, Attempt: 1, Verdict: VerdictFail}
	earlier := Attestation{Task: "b"}
	middle := Attestation{Task: "c"}
	later := fail
	later.Report = "second match"
	st := stepping{s: State{
		Tasks:    []Task{{ID: "a", PassGap: 7}},
		Evidence: []Attestation{earlier, middle, fail, later},
	}}
	st.markReturned("a", "m", 1)
	fail.ReturnedFor, fail.ReturnedKnown = "1:1:returned:7", true
	want := []Attestation{earlier, middle, fail, later}
	if !slices.Equal(st.s.Evidence, want) {
		t.Fatalf("markReturned evidence = %+v, want %+v", st.s.Evidence, want)
	}
}
