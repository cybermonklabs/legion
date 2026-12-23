package api

import (
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// declaredWaitMember is the waiting line member of an issue whose worker's declared wait gave its
// slot back.
func declaredWaitMember() *WaitingLineView {
	notSlot := false
	return &WaitingLineView{Place: 1, Length: 1, Part: "returned", Kind: waitingOnIssueKind, HoldsSlot: &notSlot,
		Reason: "It gave its admission slot back for its worker's declared wait.", WaitingOn: "CI on the pull request's head"}
}

func init() {
	registerEntryTestRows(entryTestRows{
		entry: declaredWaitLineContract,
		states: func(*testing.T) []State {
			return []State{{Issues: map[string]Issue{"LEGION-208": {Key: "LEGION-208", Generation: 1,
				Phase: phase.Implementing, Status: "in_progress", Tree: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main",
				Workers: map[claim.Role]PhaseView{}, WaitingLine: declaredWaitMember()}}}}
		},
		carry: func(state State) State {
			issues := maps.Clone(state.Issues)
			keys := slices.Sorted(maps.Keys(issues))
			if len(keys) != 0 {
				issue := issues[keys[0]]
				issue.WaitingLine = declaredWaitMember()
				issues[keys[0]] = issue
			}
			state.Issues = issues
			return state
		},
	})
}
