package admit

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The tick's silent list and the stalled-tree measure select the workers they judge as the
// silence handler does (workflow's phaseWorkerRecord): each worker of an open step, whatever phase
// the issue's record names. An issue whose record names no phase, or one no worker works while a
// step of it is open, is still selected; an issue with no open step, or of a tree that lingers, is
// not.
func TestTheSilenceSelectionIsEveryOpenStepWhateverTheIssuesPhase(t *testing.T) {
	t.Parallel()
	root := record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Project: testProject, Phase: phase.Admitted, Generation: 1}
	open := []record.RunningStep{{Task: "a", Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}, Role: claim.RoleImplementer,
		Phase: phase.Implementing}}
	for _, tc := range []struct {
		name    string
		phase   phase.Phase
		running []record.RunningStep
		lingers bool
		want    bool
	}{
		{name: "an open step on an issue whose record names no phase", running: open, want: true},
		{name: "an open retro beside the owner's acceptance, on an issue that reads accepting", phase: phase.Accepting,
			running: []record.RunningStep{
				{Task: "a", Place: record.TaskPlace{Kind: record.PlaceStep, Position: 3}, Role: claim.RoleArchitect, Phase: phase.Accepting},
				{Task: "b", Place: record.TaskPlace{Kind: record.PlaceRetro}, Role: claim.RoleImplementer, Phase: phase.Retro},
			}, want: true},
		{name: "an open step on an issue in implementing", phase: phase.Implementing, running: open, want: true},
		{name: "no open step, though the issue reads implementing", phase: phase.Implementing},
		{name: "only the owner's acceptance stands, which is no worker's step", phase: phase.Accepting,
			running: []record.RunningStep{{Task: "a", Place: record.TaskPlace{Kind: record.PlaceStep, Position: 3}, Role: claim.RoleArchitect,
				Phase: phase.Accepting}}},
		{name: "an open step of a tree that lingers", phase: phase.Implementing, running: open, lingers: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			issue := record.Issue{Key: "LEGION-209", Tree: root.Key, Project: testProject, Phase: tc.phase, Generation: 1, Running: tc.running}
			tree := root
			if tc.lingers {
				tree.LingerUntil = &fixedNow
			}
			got, ok := phaseWorkerRoot(issue, map[string]record.Issue{root.Key: tree, issue.Key: issue})
			if ok != tc.want || ok && got.Key != root.Key {
				t.Fatalf("the selection answered root %q and %t for %s, want %t", got.Key, ok, tc.name, tc.want)
			}
		})
	}
}
