package api

import (
	"maps"
	"slices"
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
		carry: func(state State) State {
			// The first issue of the golden, in key order, that has tasks gets an integration task
			// that needs and attests its first one, so the band of this entry finds an `attests` to
			// take there.
			issues := maps.Clone(state.Issues)
			for _, key := range slices.Sorted(maps.Keys(issues)) {
				issue := issues[key]
				if len(issue.Tasks) == 0 {
					continue
				}
				first := issue.Tasks[0].ID
				issue.Tasks = append(slices.Clone(issue.Tasks), TaskView{ID: "integration", State: "running",
					Needs: []string{first}, Attests: &[]string{first}, Counts: TaskCountsView{}})
				issues[key] = issue
				break
			}
			state.Issues = issues
			return state
		},
	})
}
