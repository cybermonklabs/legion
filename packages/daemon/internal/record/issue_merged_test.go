package record

import "testing"

// A merge is the issue's merge unless it went into another issue's branch as no merge of the
// issue: a task's own merge into the branch of an issue above it (MergedIntoIssueBase with
// MergedAsOwn) is the issue's merge and lets its implementation move, like a merge into the
// default branch, while any other merge into another issue's branch is neither.
func TestAMergeIntoAnAncestorsBranchIsTheIssuesMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                     string
		pr                       *PullRequest
		merged, intoIssue, moves bool
	}{
		{"none", nil, false, false, false},
		{"open", &PullRequest{State: PullRequestOpen}, false, false, true},
		{"closed", &PullRequest{State: PullRequestClosed}, false, false, false},
		{"merged into no issue's branch", &PullRequest{State: PullRequestMerged}, true, false, true},
		{"merged as its task's own into no issue's branch", &PullRequest{State: PullRequestMerged, MergedAsOwn: true}, true, false, true},
		{"merged as its task's own into an ancestor's branch", &PullRequest{State: PullRequestMerged, MergedIntoIssueBase: true, MergedAsOwn: true},
			true, false, true},
		{"merged into another issue's branch", &PullRequest{State: PullRequestMerged, MergedIntoIssueBase: true}, false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := IssueMerged(tc.pr); got != tc.merged {
				t.Errorf("IssueMerged(%+v) = %t, want %t", tc.pr, got, tc.merged)
			}
			if got := MergedIntoIssueBranch(tc.pr); got != tc.intoIssue {
				t.Errorf("MergedIntoIssueBranch(%+v) = %t, want %t", tc.pr, got, tc.intoIssue)
			}
			if got := LetsImplementationMove(tc.pr); got != tc.moves {
				t.Errorf("LetsImplementationMove(%+v) = %t, want %t", tc.pr, got, tc.moves)
			}
		})
	}
}
