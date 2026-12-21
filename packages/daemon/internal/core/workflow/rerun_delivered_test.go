package workflow

import (
	"slices"
	"testing"
)

// A start owed again after a newer commit is not delivered by the run before it (CHECK's S3OnMain
// finding C of 2026-12-20 23:4xZ, Main's ruling). The trace: task a idles at its merge with the
// reviewer's step at place 4 stale (Reruns [4]); oweRerun runs entry 5 there; a new commit owes
// entry 6 (rerunAgain with a new commit); the settle ends run 5, and the start of run 6 is refused
// because its row is gone, so the owe of entry 6 stays with no run open at place 4; then a person
// approves and dismisses that approval, which resets it with no new commit (rerunAgain, newCommit
// false). This test starts from the state that trace reaches before the dismissal: run 5 given at
// place 4, the owe of entry 6 open there, the approval reading yes.
//
// Before the fix rerunDelivered compared the owe's entry with the highest run's only by equality,
// so it read run 5 as delivered, nothing was owed again, and supersedeReruns mooted the owe of
// entry 6: nothing owed or ran at place 4, and the task idled at its merge for ever. With the fix an
// owe of that task, place and role whose entry is at least the run's says the run was not
// delivered, so the start at place 4 is owed again.
//
// Its controls: the owe's entry equal to the run's (a start owed and not yet delivered) owes again,
// as before; and with no owe at place 4 the run stands as the place's one start, and nothing more is
// owed (a dismissal brings no new commit).
func TestAStartOwedAfterANewerCommitIsNotDeliveredByTheRunBeforeIt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		owe  int64
		owes bool
	}{
		{name: "the owe of entry 6 over run 5 (the stall)", owe: 6, owes: true},
		{name: "control: the owe's entry equals the run's", owe: 5, owes: true},
		{name: "control: no owe, run 5 delivered", owe: 0, owes: false},
	} {
		start := with(abAtMerge(abYes("h2")), func(s *State) {
			s.Tasks[0].Reruns = []int64{4}
			s.Runs = append(s.Runs, run(4, Reviewer, cReviewer, 5))
			s.PullRequest.MergerTold = "hold@h2"
			s.LastEffect = 9
			if c.owe != 0 {
				s.Owed = append(s.Owed, Owed{Effect: 9, Claim: cReviewer, Task: "a", Place: 4, Role: Reviewer, Entry: c.owe})
			}
		})
		got, effects := rrStep(t, start, abReview(start, abPerson(21, "dismissed", "h2")))
		owed := rrOwed(effects, Reviewer, 4) != 0 || slices.ContainsFunc(got.Owed, func(o Owed) bool {
			return o.Task == "a" && o.Place == 4 && o.Role == Reviewer
		})
		if owed != c.owes || got.PullRequest.Approval.Yes {
			t.Errorf("%s: after the dismissal a start at place 4 is owed %v, approval yes %v, reruns %v; want owed %v and the approval no: %v",
				c.name, owed, got.PullRequest.Approval.Yes, got.Tasks[0].Reruns, c.owes, effectKinds(effects))
		}
	}
}
