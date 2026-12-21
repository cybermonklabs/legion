package projection

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The state names each pull request of an issue's set that holds its close in verifying
// (dispatch://INFRA-5910 D4) as its stored wait holds it, with its repository, number, hold and
// since, and an issue whose close waits for one alone reads, under `why`, that its close waits for
// that pull request, as close-wait.md lists it. LEGION-810 waits in verifying on
// acme/gadgets#7, whose read is owed, and acme/gadgets#8, which is open.
//
// The fault it catches: a stored wait whose pull requests the state drops, under which an issue
// held by them reads as waiting for nothing but the next read of its checks.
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

func TestStateNamesTaskHeadsThatHoldTheClose(t *testing.T) {
	t.Parallel()
	since := projectedAt.Add(-time.Hour)
	tuple := record.WaitTaskHead{CloseTaskHead: record.CloseTaskHead{
		Task: "t", Repo: "acme/gadgets", Number: 44, Head: "head-t", DefaultBranch: "main",
	}, Since: since}
	for _, tc := range []struct {
		name string
		wait record.StoredWait
		hold string
	}{
		{"unproved", record.StoredWait{UnmergedTaskHeads: []record.WaitTaskHead{tuple}},
			"open at head-t without proof on main (task t)"},
		{"checking its close", record.StoredWait{CleaningTaskHeads: []record.WaitTaskHead{tuple}},
			"awaiting Legion's cleanup check at head-t (task t)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issue := withStoredWait(t, lineIssue("LEGION-810", "LEGION-810", "testing", phase.Verifying, "A"), tc.wait)
			view, err := closeWaitView(issue)
			if err != nil {
				t.Fatal(err)
			}
			want := api.CloseWaitPullRequestView{Repo: "acme/gadgets", Number: 44, Hold: tc.hold, Since: since}
			if view == nil || !slices.Equal(view.PullRequests, []api.CloseWaitPullRequestView{want}) {
				t.Fatalf("close wait = %+v, want pull request hold %+v", view, want)
			}
			wantWhy := "It waits in verifying, and its close waits for its pull request acme/gadgets#44, which is " + tc.hold + "."
			if why := closeWaitReason(view); why != wantWhy {
				t.Fatalf("why = %q, want %q", why, wantWhy)
			}
		})
	}
}
