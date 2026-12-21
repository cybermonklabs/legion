package api

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry: planAttestsContract,
		states: func(*testing.T) []State {
			return []State{{Issues: map[string]Issue{"LEGION-208": {Key: "LEGION-208", Generation: 1,
				Phase: phase.Testing, Status: "in_progress", Tree: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main",
				Workers: map[claim.Role]PhaseView{}, Tasks: []TaskView{
					{ID: "a", State: "passed", Needs: []string{}, Counts: TaskCountsView{}},
					{ID: "integration", State: "running", Needs: []string{"a"}, Attests: &[]string{"a"}, Counts: TaskCountsView{}},
				}}}}}
		},
	})
}
