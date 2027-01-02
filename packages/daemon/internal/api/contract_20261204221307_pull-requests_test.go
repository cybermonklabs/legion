package api

import (
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry:  pullRequestsContract,
		states: func(*testing.T) []State { return []State{pullRequestsState()} },
		carry:  withPullRequests,
	})
}

var pullRequestsAt = time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)

func pullRequestsState() State {
	states := []record.PullRequestState{record.PullRequestOpen, record.PullRequestMerged, record.PullRequestClosed}
	set := make([]SetPullRequestView, len(mergeStateWords))
	for i, merge := range mergeStateWords {
		view := SetPullRequestView{PullRequestView: PullRequestView{Repo: "acme/widgets", Number: 4000 + i,
			Head: fmt.Sprintf("%040x", 4000+i), State: string(states[i%len(states)]), MergeState: string(merge)}}
		if i%2 == 0 {
			view.Task = "a"
		} else {
			view.Repo, view.Linked = "acme/gadgets", true
		}
		if i < 2 {
			view.ReviewDecision = "approved"
		}
		set[i] = view
	}
	newest := set[0].PullRequestView
	holds := []record.PullRequestHold{record.PullRequestHoldOpen, record.PullRequestHoldUnread, record.PullRequestHoldUnserved, record.PullRequestHoldUnreadable}
	held := make([]CloseWaitPullRequestView, len(holds))
	for i, hold := range holds {
		held[i] = CloseWaitPullRequestView{Repo: "acme/gadgets", Number: 4100 + i, Hold: string(hold), Since: pullRequestsAt}
	}
	since := pullRequestsAt
	return State{
		Daemon:    DaemonInfo{Project: "pulls", SchemaVersion: 1, Boots: 1, FirstBootAt: pullRequestsAt, StartedAt: pullRequestsAt},
		Admission: Admission{Cap: 2},
		Issues: map[string]Issue{
			"PULLS-1": {Key: "PULLS-1", Generation: 1, Phase: phase.Reviewing, Status: "needs_review", Tree: "PULLS-1",
				Repo: "acme/widgets", DefaultBranch: "main", Workers: map[claim.Role]PhaseView{},
				PullRequest: &newest, PullRequests: set},
			"PULLS-2": {Key: "PULLS-2", Generation: 1, Phase: phase.Verifying, Status: "testing", Tree: "PULLS-2",
				Repo: "acme/widgets", DefaultBranch: "main", Workers: map[claim.Role]PhaseView{},
				CloseWait: &CloseWaitView{Since: &since, PullRequests: held}},
		},
	}
}

func withPullRequests(state State) State {
	issues := maps.Clone(state.Issues)
	keys := slices.Sorted(maps.Keys(issues))
	if len(keys) > 0 {
		issue := issues[keys[0]]
		issue.PullRequests = pullRequestsState().Issues["PULLS-1"].PullRequests
		issues[keys[0]] = issue
	}
	state.Issues = issues
	return state
}
