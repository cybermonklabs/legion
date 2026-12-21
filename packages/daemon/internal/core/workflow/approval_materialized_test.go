package workflow

import (
	"slices"
	"testing"
)

func TestMaterializedApprovalAtTheSameHeadNeedsACompletion(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		row  Row
		want string
	}{
		{name: "GitHub vote", row: Row{Task: "a", Place: 4, Role: Reviewer,
			Decision: ReviewDecision{State: DecisionApproved, Head: "h2", Entry: 1, Review: 11}}, want: "hold@h2"},
		{name: "review completion", row: completedReviewRow(VerdictPass, DecisionApproved), want: "merge@h2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			start := abAtMerge(abYes("h2"))
			start.PullRequest.MergerTold = ""
			start.Rows[3] = tc.row
			next, effects := Step(start, abChange(abGitHub("h2"), "synchronize", false))
			if next.PullRequest.MergerTold != tc.want {
				t.Errorf("merger told %q, want %q", next.PullRequest.MergerTold, tc.want)
			}
			if !slices.ContainsFunc(effects, func(e Effect) bool {
				return e.Kind == EffectRoleMessage && e.Message.To == cMerger && e.Message.Role == Merger
			}) {
				t.Errorf("no message addressed to the merger: %v", effectKinds(effects))
			}
			owesReview := slices.ContainsFunc(effects, func(e Effect) bool {
				return e.Kind == EffectOweTask && e.Owe.Task == "a" && e.Owe.Place == 4 && e.Owe.Role == Reviewer
			})
			if want := tc.want == "hold@h2"; owesReview != want || next.PullRequest.Approval.Yes == want {
				t.Errorf("owes the reviewer: %v; approval: %+v; want owes %v and approval yes=%v", owesReview, next.PullRequest.Approval, want, !want)
			}
		})
	}
}

func TestMaterializedGitHubApprovalCannotLeaveAMergerWaitingForNoReview(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		cause string
		retro bool
	}{
		{name: "a previous reset reason", cause: "synchronize"},
		{name: "an observation from the implementing gate"},
		{name: "a forward merge before the merge step", cause: "synchronize", retro: true},
		{name: "entering the merge step with the saved vote", retro: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			start := abAtMerge(abYes("h2"))
			start.PullRequest.ResetWhy = "the head changed without a forward merge of main"
			start.Rows[3] = Row{Task: "a", Place: 4, Role: Reviewer,
				Decision: ReviewDecision{State: DecisionApproved, Head: "h2", Entry: 1, Review: 11}}
			head := "h2"
			if tc.retro {
				start.Tasks[0].At = 5
			}
			next := start
			var effects []Effect
			if !tc.retro || tc.cause != "" {
				if tc.retro {
					head = "h3"
				}
				next, effects = Step(start, abChange(abGitHub(head), tc.cause, false))
			}
			if tc.retro {
				report := retroReport(4, "reviewed the plan")
				report.Commit = head
				next, effects = Step(next, NewReport(400, report))
			}
			if next.PullRequest.Approval.Yes || next.PullRequest.MergerTold != "hold@"+head ||
				!slices.Equal(next.Tasks[0].Reruns, []int64{4}) || rrOwed(effects, Reviewer, 4) == 0 {
				t.Errorf("approval=%+v, merger told=%q, reruns=%v, effects=%v; want no approval, a hold at %s and a reviewer start at place 4",
					next.PullRequest.Approval, next.PullRequest.MergerTold, next.Tasks[0].Reruns, effectKinds(effects), head)
			}
		})
	}
}
