package api

import (
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The test rows of the pull-requests entry (contract_20261204221307_pull-requests.go,
// dispatch://INFRA-5910). The entry adds no route and no answer: it adds each issue's
// `pullRequests` and its `closeWait.pullRequests`, which the populated state golden does not carry
// until internal/daemon's seed holds a set. So the entry adds one state body that carries every key
// of both and every word of `pullRequests`' `state` and `mergeState` (states), which the records of
// the state and of the issue record are taken from, and writes `pullRequests` on one issue of
// narrowingState (carry), so its band finds something to take there and writes its own line.
func init() {
	registerEntryTestRows(entryTestRows{
		entry:  pullRequestsContract,
		states: func(*testing.T) []State { return []State{pullRequestsState()} },
		carry:  withPullRequests,
	})
}

// pullRequestsAt is the instant the entry's state body was written at.
var pullRequestsAt = time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)

// pullRequestsState is the state body this entry adds to the shape gate's bodies. PULLS-1 has one
// task, a, and a set of eight pull requests: pull request i takes value i of the merge states and
// value i of the three states of a recorded pull request, so `pullRequests` carries every word of
// both fields; the even ones are on a's branch, the first of them a's own with the reviewer's
// decision, and the odd ones are linked in another repository, each with a decision of its own.
// PULLS-2 waits in verifying, its close held by one linked pull request for each word of `hold`.
func pullRequestsState() State {
	states := []record.PullRequestState{record.PullRequestOpen, record.PullRequestMerged, record.PullRequestClosed}
	set := make([]SetPullRequestView, len(mergeStateWords()))
	for i, merge := range mergeStateWords() {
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

// withPullRequests is state with its first issue in key order holding the set of PULLS-1, written
// on a copy of its issues, so the state it was given is left as it was.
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
