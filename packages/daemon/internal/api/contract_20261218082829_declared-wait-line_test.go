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

// A caller below the entry is served the member without `waitingOn`, and the entry's own caller
// with it; serving the older caller leaves the source snapshot as it was.
func TestTheDeclaredWaitOfALineMemberIsAbsentBelowItsContract(t *testing.T) {
	t.Parallel()
	entry := entryNumber(declaredWaitLineContract)
	issue := Issue{WaitingLine: declaredWaitMember()}
	for _, contract := range []int{entry - 1, entry} {
		shaped, _ := shapeAnswer(AnswerIssueRecord, issue, contract, contract)
		line := shaped.(Issue).WaitingLine
		if got := line != nil && line.WaitingOn != ""; got != (contract == entry) {
			t.Errorf("contract %d carries the member's waitingOn %t, want %t", contract, got, contract == entry)
		}
		if line == nil || line.Kind != waitingOnIssueKind {
			t.Errorf("contract %d serves the member %+v, want its kind %q kept", contract, line, waitingOnIssueKind)
		}
	}
	if issue.WaitingLine.WaitingOn == "" {
		t.Fatal("serving an older caller changed the source snapshot")
	}
}
