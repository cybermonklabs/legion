package projection

import (
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestTheStateNamesEachPullRequestThatHoldsTheClose(t *testing.T) {
	held := projectedAt.Add(-time.Hour)
	verifying := lineIssue("LEGION-810", "LEGION-810", "testing", phase.Verifying, "A")
	verifying = withStoredWait(t, verifying, record.StoredWait{
		Entered: held.Add(-time.Hour),
		PullRequests: []record.WaitPullRequest{
			{Repo: "acme/gadgets", Number: 7, Hold: record.PullRequestHoldUnread, Since: held},
			{Repo: "acme/gadgets", Number: 8, Hold: record.PullRequestHoldOpen, Since: held},
		},
	})
	view, err := closeWaitView(verifying)
	if err != nil {
		t.Fatal(err)
	}
	want := []api.CloseWaitPullRequestView{
		{Repo: "acme/gadgets", Number: 7, Hold: "unread", Since: held},
		{Repo: "acme/gadgets", Number: 8, Hold: "open", Since: held},
	}
	if view == nil || !slices.Equal(view.PullRequests, want) {
		t.Fatalf("the close wait of %s = %+v, want the pull requests %+v", verifying.Key, view, want)
	}
	const sentence = "It waits in verifying, and its close waits for its pull request acme/gadgets#7, which is unread."
	if got := closeWaitReason(view); got != sentence {
		t.Fatalf("why of %s = %q, want %q", verifying.Key, got, sentence)
	}
}
