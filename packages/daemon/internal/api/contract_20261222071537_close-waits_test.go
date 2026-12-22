package api

import (
	"maps"
	"testing"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry: closeWaitsContract,
		states: func(*testing.T) []State {
			state := verifyingState()
			for key, issue := range state.Issues {
				issue.CloseWaits = true
				issue.CloseWaitRequester = "requester"
				state.Issues[key] = issue
			}
			return []State{state}
		},
		carry: func(state State) State {
			state.Issues = maps.Clone(state.Issues)
			issue := state.Issues[recordGoldenIssue]
			issue.CloseWaits = true
			issue.CloseWaitRequester = "requester"
			state.Issues[recordGoldenIssue] = issue
			return state
		},
	})
}
