package api

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry: experimentOwnerPlanSelectionContract,
		states: func(*testing.T) []State {
			return []State{withSelectedOwnerPlan(State{Issues: map[string]Issue{
				"LEGION-401": {Key: "LEGION-401", Tree: "LEGION-401", Generation: 1,
					Phase: phase.Admitted, Status: "in_progress", Repo: "acme/widgets", DefaultBranch: "main"},
			}})}
		},
		carry: withSelectedOwnerPlan,
	})
}

func withSelectedOwnerPlan(state State) State {
	keys := slices.Sorted(maps.Keys(state.Issues))
	if len(keys) == 0 {
		return state
	}
	state.Issues = maps.Clone(state.Issues)
	issue := state.Issues[keys[0]]
	drawnAt := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	issue.Assignments = append(slices.Clone(issue.Assignments), AssignmentView{
		Experiment: "planning", Variant: "baseline", Mode: "random", DrawnAt: &drawnAt,
		Plan: "default", OwnerPlanSelected: true,
	})
	state.Issues[keys[0]] = issue
	return state
}
