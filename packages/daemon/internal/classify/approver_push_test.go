package classify

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A merge of the base that Dispatch read as only a merge of the base carries an approval to the
// new head, unless the approver moved the branch itself: the review App's own push or synchronize
// ends the App's approval, and a person's own push ends that person's, matched by login without
// regard to case. Another account's push leaves either standing.
func TestTheApproversOwnPushEndsItsApproval(t *testing.T) {
	t.Parallel()
	const reviewed, moved = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	for _, tc := range []struct {
		name        string
		byReviewApp bool
		sender      string
		person      bool
		login       string
		stands      bool
	}{
		{name: "a push by the implementer", sender: "legion-implementer[bot]", stands: true},
		{name: "a push by the approving review App", byReviewApp: true},
		{name: "a push by the review App after a person approved", byReviewApp: true, person: true, login: "octocat", stands: true},
		{name: "the approving person's own merge of the base", sender: "OctoCat", person: true, login: "octocat"},
		{name: "another person's merge of the base", sender: "hubot", person: true, login: "octocat", stands: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pr := record.PullRequest{State: record.PullRequestOpen, Repo: "acme/widgets", Number: 42, Base: "main", HeadSHA: moved,
				ReviewDecision: &record.ReviewDecision{State: "approved", Head: reviewed, Base: "main", Person: tc.person, Login: tc.login},
				Moves:          []record.Move{{Before: reviewed, SHA: moved, Pushed: true, ByReviewApp: tc.byReviewApp, Sender: tc.sender}},
				ForwardRead: &record.ForwardRead{ForwardMergeRead: record.ForwardMergeRead{From: reviewed, Head: moved, BaseBranch: "main"},
					Answer: &dispatch.ForwardMergeAnswer{Read: true, BaseMergesOnly: true}}}
			if got := ApprovalStands(pr, reviewed); got != tc.stands {
				t.Fatalf("approval of %s stands at %s = %t, want %t", reviewed, moved, got, tc.stands)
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
		ReviewDecision: &record.ReviewDecision{State: "approved", Head: reviewed, Base: "main"}}
	pr = AdvancePullRequestHead(pr, Arrival{Before: reviewed, Sender: "legion-reviewer[bot]", ByReviewApp: true}, moved)
	if pr.HeadSHA != moved || !ApproverPushed(pr, reviewed) {
		t.Fatalf("after the review App's synchronize to %s with no push, head %s, ApproverPushed = %t; want the App's own move found",
			moved, pr.HeadSHA, ApproverPushed(pr, reviewed))
	}
	other := record.PullRequest{State: record.PullRequestOpen, Repo: "acme/widgets", Number: 42, Base: "main", HeadSHA: reviewed,
		ReviewDecision: &record.ReviewDecision{State: "approved", Head: reviewed, Base: "main"}}
	other = AdvancePullRequestHead(other, Arrival{Before: reviewed, Sender: "legion-implementer[bot]"}, moved)
	if ApproverPushed(other, reviewed) {
		t.Fatal("the implementer's synchronize with no push was read as the approving App's own move")
	}
}
