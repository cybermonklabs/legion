package api

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// The test rows of the merge-window-waits entry (contract_20261130042026_merge-window-waits.go,
// dispatch://INFRA-6597). The entry adds no route and no answer, only the whole state's
// `mergeWaits` and `mergeWaitsUnread`, which the route writes from its own read of Dispatch, after
// the source's state: a state the source answers with either is served with the route's own. So
// the state servers of these tests read the merge waits a state body carries from a Dispatch that
// answers them (stateOptions, fixtureMergeWaits), and a body that carries none from no Dispatch,
// which the route serves as unread (mergeWaitsNoClient). The entry adds two state bodies (states):
// one whose waits carry every key and both words of `state`, and one whose waits are unread; and
// writes the waits into narrowingState (carry), so its band finds them there and writes its line.
func init() {
	registerEntryTestRows(entryTestRows{
		entry:  mergeWindowWaitsContract,
		states: mergeWindowWaitsStates,
		carry:  withMergeWindowWaits,
	})
}

// mergeWindowWaitsAt is the instant the receipts of these rows were posted at.
var mergeWindowWaitsAt = time.Date(2026, 11, 30, 4, 12, 9, 0, time.UTC)

// mergeWindowWaitsShown is a merge-window read as the state shows it: one issue whose receipt is
// current, with every key of a receipt, a wait and an inherited rank, and one whose receipt is
// unknown, with its reason, no wait and no rank.
func mergeWindowWaitsShown() []IssueMergeWaitsView {
	at := mergeWindowWaitsAt
	return []IssueMergeWaitsView{
		{Issue: "MERGE-7", State: dispatch.MergeWaitsCurrent, Repo: "acme/widgets", HeadSHA: "4f2a9c1", CheckRunID: 991,
			ReceiptSeq: 12, PostedAt: &at, Waits: []MergeOrderWaitView{{Predecessor: "MERGE-3", Reason: "order_pending"}},
			InheritedRank: &InheritedRankView{Ranks: []string{"0|hzzzzz:"}, LentBy: []string{"MERGE-2"}}},
		{Issue: "MERGE-9", State: dispatch.MergeWaitsUnknown, Unknown: "no_receipt", Waits: []MergeOrderWaitView{}},
	}
}

// mergeWindowWaitsStates is the two state bodies of the entry: one whose merge waits were read,
// one whose read did not answer.
func mergeWindowWaitsStates(t *testing.T) []State {
	t.Helper()
	state := func(project string) State {
		return State{
			Daemon: DaemonInfo{
				Project:       project,
				SchemaVersion: 1,
				Boots:         1,
				FirstBootAt:   time.Date(2026, 11, 20, 14, 3, 27, 0, time.UTC),
				StartedAt:     time.Date(2026, 11, 30, 4, 0, 0, 0, time.UTC),
			},
			Admission: Admission{Cap: 1},
			Issues:    map[string]Issue{},
			Settings:  SettingsOf(minimalSettingsConfig(t)),
		}
	}
	read, unread := state("merge"), state("merge-unread")
	read.MergeWaits = mergeWindowWaitsShown()
	unread.MergeWaitsUnread = mergeWaitsNoClient
	return []State{read, unread}
}

// withMergeWindowWaits is state with the merge waits of mergeWindowWaitsShown read, and no reason
// they are unread.
func withMergeWindowWaits(state State) State {
	state.MergeWaits, state.MergeWaitsUnread = mergeWindowWaitsShown(), ""
	return state
}

// fixtureMergeWaits is a Dispatch whose one read the state route makes answers the merge waits a
// state body carries, as Dispatch's route would answer them. It answers nothing else: the routes
// these tests ask through it read nothing more of Dispatch.
type fixtureMergeWaits struct {
	dispatch.Client
	shown []IssueMergeWaitsView
}

// ProjectMergeWaits answers shown as the client reads it from Dispatch, which the route shows as
// shown again (MergeWaitsViewsOf).
func (f fixtureMergeWaits) ProjectMergeWaits(_ context.Context, project string) (dispatch.ProjectMergeWaits, error) {
	issues := make([]dispatch.IssueMergeWaits, len(f.shown))
	for i, view := range f.shown {
		waits := make([]dispatch.MergeWait, len(view.Waits))
		for j, wait := range view.Waits {
			waits[j] = dispatch.MergeWait(wait)
		}
		issue := dispatch.IssueMergeWaits{Issue: view.Issue, State: view.State, Unknown: view.Unknown, Repo: view.Repo,
			HeadSHA: view.HeadSHA, CheckRunID: view.CheckRunID, ReceiptSeq: view.ReceiptSeq, PostedAt: view.PostedAt, Waits: waits}
		if rank := view.InheritedRank; rank != nil {
			issue.InheritedRank = &dispatch.InheritedRank{Ranks: rank.Ranks, LentBy: rank.LentBy}
		}
		issues[i] = issue
	}
	return dispatch.ProjectMergeWaits{Project: project, Issues: issues}, nil
}
