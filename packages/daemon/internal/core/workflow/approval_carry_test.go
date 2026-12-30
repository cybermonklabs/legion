package workflow

import "testing"

// The reviewer app approved h1, and the task's pull request is now at h2. Where Dispatch answered that
// h2 adds only merges of the base to h1 (Task.Forward), the approval counts at h2. Until an answer of
// that pair comes, the round asks for it and tells no one. A no, a person's approval, or a task that
// names no head of its pull request is stuck as before.
func TestTheReviewersApprovalCarriesAcrossMergesOfTheBase(t *testing.T) {
	t.Parallel()
	asked := ReadForward{Task: "a", From: "h1", To: "h2"}
	for _, tc := range []struct {
		name     string
		pullHead string
		forward  Forward
		person   bool
		reads    bool
		moves    bool
		stuck    bool
	}{
		{name: "no answer yet: the round asks Dispatch and tells no one", pullHead: "h2", reads: true},
		{name: "Dispatch answers that h2 only merges the base into h1: the approval counts at h2", pullHead: "h2",
			forward: Forward{From: "h1", To: "h2", Carries: true}, moves: true},
		{name: "Dispatch answers that h2 adds other commits: the owner is told the round is stuck", pullHead: "h2",
			forward: Forward{From: "h1", To: "h2"}, stuck: true},
		{name: "an answer of another pair: the round asks for its own pair", pullHead: "h2",
			forward: Forward{From: "h0", To: "h2", Carries: true}, reads: true},
		{name: "a person's approval: the round asks nothing and is stuck as before", pullHead: "h2", person: true, stuck: true},
		{name: "control: a task that names no head of its pull request is stuck as before", stuck: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			start := with(atReviewing(DecisionApproved, "h1"), func(s *State) {
				s.Tasks[0].PullHead, s.Tasks[0].Forward = tc.pullHead, tc.forward
				if tc.pullHead != "" {
					s.Tasks[0].PullState = PullRequestOpen
				}
				s.Rows[3].Decision.Person = tc.person
			})
			got, effects := Step(start, NewReport(200, reviewerReport()))
			var reads []ReadForward
			stuck := 0
			for _, e := range effects {
				switch {
				case e.Kind == EffectReadForward:
					reads = append(reads, e.Forward)
				case e.Kind == EffectNotice && e.Notice.Kind == NoticeReviewStuck:
					stuck++
				}
			}
			if tc.reads != (len(reads) == 1 && reads[0] == asked) || !tc.reads && len(reads) != 0 {
				t.Errorf("reads asked = %+v, want %+v asked: %t", reads, asked, tc.reads)
			}
			if want := map[bool]int{true: 1}[tc.stuck]; stuck != want {
				t.Errorf("stuck notices = %d, want %d; effects %+v", stuck, want, effects)
			}
			if moved := got.Tasks[0].At != 4; moved != tc.moves {
				t.Errorf("task a is at place %d after the completion, want it moved past the review: %t; effects %+v",
					got.Tasks[0].At, tc.moves, effects)
			}
		})
	}
}
