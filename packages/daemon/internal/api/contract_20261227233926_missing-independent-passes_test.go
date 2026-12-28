package api

import (
	"maps"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry: missingIndependentPassesContract,
		states: func(*testing.T) []State {
			issue := missingIndependentPassesIssue()
			return []State{{Issues: map[string]Issue{issue.Key: issue}}}
		},
		carry: func(state State) State {
			issue := missingIndependentPassesIssue()
			state.Issues = maps.Clone(state.Issues)
			state.Issues[issue.Key] = issue
			return state
		},
	})
}

func missingIndependentPassesIssue() Issue {
	return Issue{Key: "LEGION-403", Tree: "LEGION-403", Generation: 1,
		Phase: phase.Reviewing, Status: "in_progress", Tasks: []TaskView{{
			ID: "ship", State: "running", Wait: "attestation", Needs: []string{"input"},
			MissingIndependentPasses: []IndependentPassView{{Task: "input", Head: "head-input"}},
		}}}
}
