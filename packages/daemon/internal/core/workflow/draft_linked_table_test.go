package workflow

import "testing"

// TestLinkedDraftTable is the run of LEGION's ruling of 2026-12-17 23:05Z (INFRA-3570): the engine
// leaves a linked draft out of the review round (workflow's mergesInRound), and the core keeps that
// rule. Task a is at reviewing, the reviewer's row holding a person's approval of h2, its own pull
// request o/r#7 open at h2 and clean; the reviewer completes at h2. Each subtest is the Lean theorem
// of the same name in Cores/Workflow/Witnesses/DraftLinked.lean.
func TestLinkedDraftTable(t *testing.T) {
	t.Parallel()
	person := reviewing(ReviewDecision{State: DecisionApproved, Head: "h2", Person: true}, pull(nil))
	linked := func(draft bool) State {
		return with(person, func(s *State) {
			s.Linked = []PullRequest{{State: PullRequestOpen, Head: "l1", Repo: "o/r", Number: 9, Draft: draft}}
		})
	}
	draft, ready := linked(true), linked(false)
	for _, c := range []sequence{
		{
			name:    "no_linked_moves",
			control: "a person's approval of the head the reviewer completed at does not end the round",
			start:   person,
			steps:   []step{{NewReport(200, reviewerReport()), movedToRetro(person, "reviewer"), retroOwed()}},
		},
		{
			name:    "draft_linked_moves",
			control: "the round judges a linked draft, which the engine leaves out of it (mergesInRound)",
			start:   draft,
			steps: []step{{NewReport(200, reviewerReport()), with(movedToRetro(person, "reviewer"), func(s *State) { s.Linked = draft.Linked }),
				retroOwed()}},
		},
		{
			name:    "ready_linked_stuck",
			control: "the round passes over a linked pull request that is no draft",
			start:   ready,
			// The round answers nothing, so the reviewer is asked for the round's obligation after the
			// review-stuck notice (site (ii), the copy at infra-6532/row7-row8-fix 0c7a203b).
			steps: []step{{NewReport(200, reviewerReport()), rounded(with(completed(ready, "reviewer", 200), func(s *State) {
				s.Linked[0].Decision.Stuck = []string{"undecided@l1"} // told once per head and cause (S3, N2)
				s.LastEffect = 2
			}), "a", 2),
				[]Effect{stuckNotice(1, "the reviewer completed its round on pull request o/r#9 with no review that decides it: only an APPROVE of head l1"+undecidedSuffix, reviewerTopic),
					roundAsked(2, "a", 4)}}},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			runSequence(t, c)
		})
	}
}
