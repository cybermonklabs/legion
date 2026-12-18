package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// The approval of the task's own pull request at its merge (INFRA-3570 R13, design rows 12 and 13;
// LEGION's Q1-Q9; S3): a new head waits for the comparison of a forward merge from the approved
// head, which the core asks and bounds as an obligation of its own (Q4), and the merger holds; an
// answer that every commit the base lacks is a forward merge, none of them the approver's, carries
// the approval to the head, closes the obligation, and tells the merger it may merge that head (A8,
// Q7). The expected states and effects are the rules' own, written out here, not Step's answers.
func TestStepApproval(t *testing.T) {
	t.Parallel()
	for _, c := range approvalSequences() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			runSequence(t, c)
		})
	}
}

// approvedAtMerge is task a at its merge (place 6), the merger's run of entry 1 given, its own pull
// request o/r#7 open at h2 on main, approved at h2 by the reviewer, whose row at place 4 holds that
// approval.
func approvedAtMerge() State {
	return with(atRetro(), func(s *State) {
		s.Tasks[0].At = 6
		s.Runs = append(s.Runs, run(6, Merger, cMerger, 1))
		s.PullRequest.State, s.PullRequest.Head, s.PullRequest.Base = PullRequestOpen, "h2", "main"
		s.PullRequest.Approval = Approval{Head: "h2", Base: "main", Approver: cReviewer, At: "h2"}
		s.LastEffect = 0
	})
}

func approvalSequences() []sequence {
	start := approvedAtMerge()
	atH3 := start.PullRequest
	atH3.Head = "h3"
	pending := with(start, func(s *State) {
		s.PullRequest.Head = "h3"
		s.PullRequest.Approval.State, s.PullRequest.Approval.At, s.PullRequest.Approval.Asked = ApprovalPending, "h3", 1
		s.PullRequest.Approval.Told = "hold@h3"
		s.LastEffect = 3
	})
	carried := with(pending, func(s *State) {
		s.PullRequest.Approval.State, s.PullRequest.Approval.Asked, s.PullRequest.Approval.Told = "", 0, "merge@h3"
		s.LastEffect = 5
	})
	subject := "LEG-7/o/r#7/comparison"
	return []sequence{
		{
			name:    "a new head of the approved pull request at its merge asks the comparison of a forward merge, and an answer that carries tells the merger to merge it",
			control: "a new head carries the approval with no comparison asked (approvalOnHead), or an answer carries nothing (forwardOn)",
			start:   start,
			steps: []step{
				{NewPullRequest(300, PullRequestEvent{Task: "a", PullRequest: atH3, Cause: "synchronize"}), pending, []Effect{
					{ID: 1, Kind: EffectReadForward, Forward: ForwardAnswer{Repo: "o/r", Number: 7, From: "h2", Head: "h3", Base: "main"}},
					{ID: 2, Kind: EffectOpen, Open: core.Open{Kind: ObligationComparison, Subject: subject, Episode: 1, Owner: owner,
						WorkLimit: core.ComparisonBound}},
					{ID: 3, Kind: EffectRoleMessage, Message: Message{To: cMerger, Role: Merger,
						Body: "Do not merge pull request o/r#7 now: the comparison of the forward merge from h2 to h3 has no answer yet."}},
				}},
				{NewPullRequest(400, PullRequestEvent{Task: "a", PullRequest: atH3, Cause: CauseForward,
					Forward: ForwardAnswer{Repo: "o/r", Number: 7, From: "h2", Head: "h3", Base: "main", Read: true, Carries: true,
						Authors: []string{cImplementer}}}), carried, []Effect{
					{ID: 4, Kind: EffectClose, Close: core.Close{Kind: ObligationComparison, Subject: subject, Episode: 1, Outcome: core.Answered}},
					{ID: 5, Kind: EffectRoleMessage, Message: Message{To: cMerger, Role: Merger,
						Body: "The approval of pull request o/r#7 stands at head h3: merge that head only."}},
				}},
			},
		},
	}
}
