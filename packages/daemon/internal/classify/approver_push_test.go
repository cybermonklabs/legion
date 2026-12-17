package classify

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// The approver's own commit is a reset of its approval (R13), even where the commits only merge the
// base: the review App's own push or synchronize resets the App's approval, and a person's own push
// resets that person's, matched by login without regard to case. Another account's push resets
// neither. ApproverPushed judges the move from the head before it, never the approved head.
func TestTheApproversOwnPushEndsItsApproval(t *testing.T) {
	t.Parallel()
	const before, moved = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	for _, tc := range []struct {
		name        string
		byReviewApp bool
		sender      string
		person      bool
		login       string
		pushed      bool
	}{
		{name: "a push by the implementer", sender: "legion-implementer[bot]"},
		{name: "a push by the approving review App", byReviewApp: true, pushed: true},
		{name: "a push by the review App after a person approved", byReviewApp: true, person: true, login: "octocat"},
		{name: "the approving person's own merge of the base", sender: "OctoCat", person: true, login: "octocat", pushed: true},
		{name: "another person's merge of the base", sender: "hubot", person: true, login: "octocat"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pr := record.PullRequest{State: record.PullRequestOpen, Repo: "acme/widgets", Number: 42, Base: "main", HeadSHA: moved,
				ReviewDecision: &record.ReviewDecision{State: "approved", Head: "0000000000000000000000000000000000000000", Person: tc.person, Login: tc.login},
				Moves:          []record.Move{{Before: before, SHA: moved, Pushed: true, ByReviewApp: tc.byReviewApp, Sender: tc.sender}}}
			if got := ApproverPushed(pr, before); got != tc.pushed {
				t.Fatalf("the approver pushed the move from %s to %s = %t, want %t", before, moved, got, tc.pushed)
			}
		})
	}
}

// The synchronize of a head names who moved the branch even where GitHub never delivered the push:
// the arrival waits for that push and makes no move, but its step of the head run keeps the sender
// and the review App's mark, so the App's own merge of the base still ends the App's approval.
func TestASynchronizeByTheReviewAppEndsItsApprovalWhereThePushWasLost(t *testing.T) {
	t.Parallel()
	const reviewed, moved = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	pr := record.PullRequest{State: record.PullRequestOpen, Repo: "acme/widgets", Number: 42, Base: "main", HeadSHA: reviewed,
		ReviewDecision: &record.ReviewDecision{State: "approved", Head: reviewed}}
	pr = AdvancePullRequestHead(pr, Arrival{Before: reviewed, Sender: "legion-reviewer[bot]", ByReviewApp: true}, moved)
	if pr.HeadSHA != moved || !ApproverPushed(pr, reviewed) {
		t.Fatalf("after the review App's synchronize to %s with no push, head %s, ApproverPushed = %t; want the App's own move found",
			moved, pr.HeadSHA, ApproverPushed(pr, reviewed))
	}
	other := record.PullRequest{State: record.PullRequestOpen, Repo: "acme/widgets", Number: 42, Base: "main", HeadSHA: reviewed,
		ReviewDecision: &record.ReviewDecision{State: "approved", Head: reviewed}}
	other = AdvancePullRequestHead(other, Arrival{Before: reviewed, Sender: "legion-implementer[bot]"}, moved)
	if ApproverPushed(other, reviewed) {
		t.Fatal("the implementer's synchronize with no push was read as the approving App's own move")
	}
}
