package api

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry: missingIndependentPassesContract,
		states: func(*testing.T) []State {
			return []State{{Issues: map[string]Issue{
				"LEGION-403": {Key: "LEGION-403", Tree: "LEGION-403", Generation: 1,
					Phase: phase.Reviewing, Status: "in_progress", Tasks: []TaskView{{
						ID: "ship", State: "running", Wait: "attestation", Needs: []string{"input"},
						MissingIndependentPasses: []IndependentPassView{{Task: "input", Head: "head-input"}},
					}}},
			}}}
		},
	})
}
