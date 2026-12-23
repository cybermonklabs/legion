package api

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// The branch-refused entry's rows of this package's test tables (entryTestRows): a state body
// holding an issue whose branch row GitHub refused for good, carrying every key of the
// `branchRefused` it adds, and that key carried into narrowingState, so the entry's band finds it
// there and writes its own line.
func init() {
	registerEntryTestRows(entryTestRows{
		entry:  branchRefusedContract,
		states: func(*testing.T) []State { return []State{branchRefusedState()} },
		answers: func(*testing.T) map[AnswerID]answerFixture {
			// The field census marshals bodies without shaping. Give it the historical
			// wire bodies separately from the inputs the routes serve at every contract.
			contract := entryNumber(branchRefusedContract)
			historical := stateFor(branchRefusedState(), contract, contract, nil)
			return map[AnswerID]answerFixture{
				AnswerState:       {bodies: []any{historical}},
				AnswerIssueRecord: {bodies: []any{historical.Issues["LEGION-208"]}},
			}
		},
		carry: func(state State) State {
			// The first issue of the golden, in key order, carries the refusal, so the band of this
			// entry finds a branchRefused to take there.
			issues := maps.Clone(state.Issues)
			keys := slices.Sorted(maps.Keys(issues))
			if len(keys) > 0 {
				issue := issues[keys[0]]
				issue.BranchRefused = branchRefusedState().Issues["LEGION-208"].BranchRefused
				issues[keys[0]] = issue
			}
			state.Issues = issues
			return state
		},
	})
}

// branchRefusedState is a state holding an issue whose branch row GitHub refused for good, with
// every key of its branchRefused, and an issue at work that holds no refusal.
func branchRefusedState() State {
	at := time.Date(2026, 11, 27, 21, 30, 0, 0, time.UTC)
	return State{
		Daemon: DaemonInfo{Project: "legion", SchemaVersion: 1, Boots: 1, FirstBootAt: at, StartedAt: at},
		Issues: map[string]Issue{
			"LEGION-208": {Key: "LEGION-208", Generation: 2, Phase: phase.Admitted, Status: "in_progress", Tree: "LEGION-208",
				Repo: "acme/widgets", DefaultBranch: "main", Workers: map[claim.Role]PhaseView{},
				BranchRefused: &BranchRefusedView{Row: 121, Write: "move", Kind: "no-node-id",
					Reason: "move the branch of LEGION-208 to main for its next change: read the node id of acme/widgets: GitHub named none", At: at}},
			"LEGION-209": {Key: "LEGION-209", Generation: 1, Phase: phase.Implementing, Status: "in_progress", Tree: "LEGION-209",
				Repo: "acme/widgets", DefaultBranch: "main", Workers: map[claim.Role]PhaseView{}},
		},
	}
}
