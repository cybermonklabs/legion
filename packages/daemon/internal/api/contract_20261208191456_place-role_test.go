package api

import (
	"maps"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// The place-role entry adds one issue key and a band, but no route or answer. Its state body
// carries the original placeRole fixtures' implementer, deployment-role and held deployment-role
// values; stateFixtures also supplies their issues to the issue-record answer. The carry puts the
// key on a copy of narrowingState's issues so the band's removal writes its own line.
func init() {
	registerEntryTestRows(entryTestRows{
		entry: placeRoleContract,
		states: func(*testing.T) []State {
			return []State{{Issues: map[string]Issue{
				"LEGION-208": {Key: "LEGION-208", Generation: 3, Phase: phase.Implementing,
					PlaceRole: "implementer", Status: "in_progress", Tree: "LEGION-208"},
				"LEGION-240": {Key: "LEGION-240", Generation: 1, Phase: phase.Step,
					StepRole: "checker", PlaceRole: "checker", Status: "in_progress", Tree: "LEGION-240"},
				"LEGION-241": {Key: "LEGION-241", Generation: 1, Phase: phase.Held,
					StepRole: "checker", PlaceRole: "checker", Status: "in_progress", Tree: "LEGION-241"},
			}}}
		},
		carry: func(state State) State {
			issues := maps.Clone(state.Issues)
			issue := issues["LEGION-208"]
			issue.PlaceRole = "implementer"
			issues["LEGION-208"] = issue
			state.Issues = issues
			return state
		},
	})
}
