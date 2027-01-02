package api

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry:  productionChecksContract,
		states: func(*testing.T) []State { return []State{productionChecksState()} },
		carry: func(state State) State {
			fixture := productionChecksState().Issues["LEGION-208"]
			issues := maps.Clone(state.Issues)
			keys := slices.Sorted(maps.Keys(issues))
			if len(keys) > 0 {
				issue := issues[keys[0]]
				issue.Check, issue.ProductionChecks = fixture.Check, fixture.ProductionChecks
				issue.CloseWait = fixture.CloseWait
				issues[keys[0]] = issue
			}
			state.Issues = issues
			return state
		},
	})
}

func productionChecksState() State {
	first := time.Date(2026, 11, 28, 8, 0, 0, 0, time.UTC)
	second := first.Add(time.Hour)
	wake := second.Add(time.Hour)
	checks := []CheckView{
		{Repo: "acme/widgets", PullRequest: 42, MergeCommit: "merge-first", OpenedAt: first, Role: string(claim.RoleTester),
			Looks: 1, NextWakeAt: wake, LastWake: &CheckWakeView{Kind: "merge", Detail: "merge-first", At: first}},
		{Repo: "acme/widgets", PullRequest: 43, MergeCommit: "merge-second", OpenedAt: second, Role: string(claim.RoleTester),
			Looks: 1, LookOpen: true, NextWakeAt: wake, LastWake: &CheckWakeView{Kind: "merge", Detail: "merge-second", At: second}},
	}
	wait := &CloseWaitView{Since: &first, Production: &CloseWaitProductionView{State: "open", Generation: 2, Merge: "merge-first", Since: first},
		ProductionChecks: []CloseWaitProductionView{
			{State: "not_run", Generation: 2, Merge: "merge-previous", OpenedAt: new(first.Add(-time.Hour)), Outcome: "not_run", Since: first},
			{State: "open", Generation: 2, Merge: "merge-first", OpenedAt: &first, NextLookAt: &wake, Since: first},
			{State: "open", Generation: 2, Merge: "merge-second", OpenedAt: &second, Since: second},
		}}
	return State{
		Daemon: DaemonInfo{Project: "legion", SchemaVersion: 1, Boots: 1, FirstBootAt: first, StartedAt: first},
		Issues: map[string]Issue{
			"LEGION-208": {Key: "LEGION-208", Generation: 2, Phase: phase.Verifying, Status: "testing", Tree: "LEGION-208",
				Repo: "acme/widgets", DefaultBranch: "main", Workers: map[claim.Role]PhaseView{}, Check: &checks[1], ProductionChecks: checks, CloseWait: wait},
		},
	}
}
