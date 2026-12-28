package projection

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestProjectShowsEveryIssueItsTreeRootsMemoryDraw(t *testing.T) {
	drawnAt := projectedAt.Add(-48 * time.Hour)
	issue := func(key, tree string, at phase.Phase, status, rank string) record.Issue {
		return record.Issue{
			Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: tree,
			Phase: at, Status: status, Rank: rank, HandedOver: true,
		}
	}
	store := projectionStore{
		issues: []record.Issue{
			issue("LEGION-208", "LEGION-208", phase.Implementing, "in_progress", "A"),
			issue("LEGION-209", "LEGION-208", phase.Admitted, "in_progress", "B"),
			issue("LEGION-210", "LEGION-208", phase.Done, "done", "C"),
			issue("LEGION-211", "LEGION-211", phase.Implementing, "in_progress", "D"),
			issue("LEGION-212", "LEGION-212", phase.Implementing, "in_progress", "E"),
			issue("LEGION-213", "LEGION-213", phase.Implementing, "in_progress", "F"),
			issue("LEGION-214", "LEGION-214", phase.Implementing, "in_progress", "G"),
		},
		assignments: map[string][]record.Assignment{
			"LEGION-208": {{Experiment: "memory", Unit: "tree", Variant: "memory", Mode: "random", DrawnAt: &drawnAt}},
			"LEGION-212": {{Experiment: "memory", Unit: "tree", Variant: "none", Mode: "random", DrawnAt: &drawnAt}},
			"LEGION-213": {{Experiment: "memory", Unit: "tree", Mode: "off", DrawnAt: &drawnAt}},
			"LEGION-214": {{Experiment: "memory", Unit: "tree", Carried: true}},
		},
	}

	got, err := Project(context.Background(), Inputs{Store: store, Project: "LEGION", Now: projectedAt})
	if err != nil {
		t.Fatalf("Project: %v", err)
	}
	for _, key := range []string{"LEGION-208", "LEGION-209", "LEGION-210"} {
		view := got.Issues[key]
		if view.MemoryGroup != "memory" || view.MemoryDrawMode != "random" ||
			view.MemoryDrawnAt == nil || !view.MemoryDrawnAt.Equal(drawnAt) {
			t.Errorf("%s = group %q drawn as %q at %v, want its root's memory, random, %s",
				key, view.MemoryGroup, view.MemoryDrawMode, view.MemoryDrawnAt, drawnAt)
		}
	}
	if view := got.Issues["LEGION-211"]; view.MemoryGroup != "" || view.MemoryDrawMode != "" || view.MemoryDrawnAt != nil {
		t.Errorf("the undrawn tree's root = group %q drawn as %q at %v, want none of the three",
			view.MemoryGroup, view.MemoryDrawMode, view.MemoryDrawnAt)
	}
	if view := got.Issues["LEGION-212"]; view.MemoryGroup != "none" || view.MemoryDrawMode != "random" ||
		view.MemoryDrawnAt == nil || !view.MemoryDrawnAt.Equal(drawnAt) {
		t.Errorf("the tree drawn into the control arm = group %q drawn as %q at %v, want none, random, %s",
			view.MemoryGroup, view.MemoryDrawMode, view.MemoryDrawnAt, drawnAt)
	}
	if view := got.Issues["LEGION-213"]; view.MemoryGroup != "none" || view.MemoryDrawMode != "off" ||
		view.MemoryDrawnAt == nil || !view.MemoryDrawnAt.Equal(drawnAt) {
		t.Errorf("the tree drawn under mode off = group %q drawn as %q at %v, want none, off, %s",
			view.MemoryGroup, view.MemoryDrawMode, view.MemoryDrawnAt, drawnAt)
	}
	settled := got.Issues["LEGION-214"]
	if settled.MemoryGroup != "" || settled.MemoryDrawMode != "" || settled.MemoryDrawnAt != nil {
		t.Errorf("the tree a hand-over settled at no arm = group %q drawn as %q at %v, want none of the three",
			settled.MemoryGroup, settled.MemoryDrawMode, settled.MemoryDrawnAt)
	}
	if want := []api.AssignmentView{{Experiment: "memory"}}; !reflect.DeepEqual(settled.Assignments, want) {
		t.Errorf("the settled tree runs under %+v, want %+v: the row rides with its empty arm", settled.Assignments, want)
	}
}

func TestProjectAnswersTheMemoryFieldsOfAProjectThatDeclaresNothing(t *testing.T) {
	drawnAt := projectedAt.Add(-48 * time.Hour)
	issue := func(key, tree, rank string) record.Issue {
		return record.Issue{
			Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: tree,
			Phase: phase.Implementing, Status: "in_progress", Rank: rank, HandedOver: true,
		}
	}
	store := projectionStore{
		issues: []record.Issue{
			issue("LEGION-208", "LEGION-208", "A"),
			issue("LEGION-209", "LEGION-208", "B"),
		},
		assignments: map[string][]record.Assignment{
			"LEGION-208": {{Experiment: config.MemoryExperimentName, Unit: "tree", Mode: string(config.ExperimentOff), DrawnAt: &drawnAt}},
		},
	}

	got, err := Project(context.Background(), Inputs{Store: store, Project: "LEGION", Experiments: config.Project{}.ExperimentsDeclared("projects.LEGION"), Now: projectedAt})
	if err != nil {
		t.Fatalf("Project: %v", err)
	}
	for _, key := range []string{"LEGION-208", "LEGION-209"} {
		view := got.Issues[key]
		if view.MemoryGroup != "none" || view.MemoryDrawMode != "off" ||
			view.MemoryDrawnAt == nil || !view.MemoryDrawnAt.Equal(drawnAt) {
			t.Errorf("%s = group %q drawn as %q at %v, want none, off, %s",
				key, view.MemoryGroup, view.MemoryDrawMode, view.MemoryDrawnAt, drawnAt)
		}
	}
}

func TestProjectShowsEveryIssueTheExperimentsItRunsUnder(t *testing.T) {
	drawnAt := projectedAt.Add(-48 * time.Hour)
	issue := func(key, tree string, rank string) record.Issue {
		return record.Issue{
			Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: tree,
			Phase: phase.Implementing, Status: "in_progress", Rank: rank, HandedOver: true,
		}
	}
	store := projectionStore{
		issues: []record.Issue{
			issue("LEGION-208", "LEGION-208", "A"),
			issue("LEGION-209", "LEGION-208", "B"),
			issue("LEGION-210", "LEGION-208", "C"),
			issue("LEGION-211", "LEGION-211", "D"),
		},
		assignments: map[string][]record.Assignment{
			"LEGION-208": {
				{Experiment: "memory", Unit: "tree", Variant: "memory", Mode: "random", DrawnAt: &drawnAt},
				{Experiment: "plan-length", Unit: "issue", Variant: "short", Mode: "random", DrawnAt: &drawnAt},
			},
			"LEGION-209": {{Experiment: "plan-length", Unit: "issue", Variant: "long", Mode: "random", DrawnAt: &drawnAt}},
		},
	}

	got, err := Project(context.Background(), Inputs{Store: store, Project: "LEGION", Now: projectedAt})
	if err != nil {
		t.Fatalf("Project: %v", err)
	}
	memory := api.AssignmentView{Experiment: "memory", Variant: "memory", Mode: "random", DrawnAt: &drawnAt}
	for key, want := range map[string][]api.AssignmentView{
		"LEGION-208": {memory, {Experiment: "plan-length", Variant: "short", Mode: "random", DrawnAt: &drawnAt}},
		"LEGION-209": {memory, {Experiment: "plan-length", Variant: "long", Mode: "random", DrawnAt: &drawnAt}},
		"LEGION-210": {memory},
		"LEGION-211": nil,
	} {
		if got := got.Issues[key].Assignments; !reflect.DeepEqual(got, want) {
			t.Errorf("%s runs under %+v, want %+v", key, got, want)
		}
	}
}

func TestProjectOrdersEveryIssuesAssignmentsAsTheProjectDeclaresThem(t *testing.T) {
	drawnAt := projectedAt.Add(-48 * time.Hour)
	root := record.Issue{
		Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-208",
		Phase: phase.Implementing, Status: "in_progress", Rank: "A", HandedOver: true,
	}
	child := root
	child.Key, child.Rank = "LEGION-209", "B"
	row := func(experiment, unit, variant string) record.Assignment {
		return record.Assignment{Experiment: experiment, Unit: unit, Variant: variant, Mode: "random", DrawnAt: &drawnAt}
	}
	store := projectionStore{
		issues: []record.Issue{root, child},
		assignments: map[string][]record.Assignment{
			"LEGION-208": {row("dropped", "tree", "on"), row("memory", "tree", "memory"), row("review-depth", "tree", "deep")},
			"LEGION-209": {row("plan-length", "issue", "long")},
		},
	}
	memory := config.Experiment{
		Name: config.MemoryExperimentName, Mode: config.ExperimentRandom, Unit: config.ExperimentTree,
		Variants: []config.Variant{{Name: "memory", Weight: 1}, {Name: "none", Weight: 1}},
	}
	named := func(t *testing.T, views []api.AssignmentView) []string {
		t.Helper()
		names := make([]string, len(views))
		for i, view := range views {
			names[i] = view.Experiment
		}
		return names
	}

	block, err := Project(context.Background(), Inputs{Store: store, Project: "LEGION", Experiments: []config.Experiment{memory}, Now: projectedAt})
	if err != nil {
		t.Fatalf("Project: %v", err)
	}
	if got, want := named(t, block.Issues["LEGION-208"].Assignments), []string{"memory", "dropped", "review-depth"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the block-only deployment serves %v, want %v: the one declared experiment first, then the undeclared rows in their names", got, want)
	}

	declared := []config.Experiment{
		memory,
		{Name: "review-depth", Mode: config.ExperimentOn, Unit: config.ExperimentTree, OnVariant: "deep",
			Variants: []config.Variant{{Name: "deep", Weight: 1}, {Name: "shallow", Weight: 1}}},
		{Name: "plan-length", Mode: config.ExperimentRandom, Unit: config.ExperimentIssue,
			Variants: []config.Variant{{Name: "long", Weight: 1}, {Name: "short", Weight: 1}}},
	}
	got, err := Project(context.Background(), Inputs{Store: store, Project: "LEGION", Experiments: declared, Now: projectedAt})
	if err != nil {
		t.Fatalf("Project: %v", err)
	}
	if got, want := named(t, got.Issues["LEGION-208"].Assignments), []string{"memory", "review-depth", "dropped"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the root serves %v, want %v: the file's order, with the experiment it no longer names last", got, want)
	}
	if got, want := named(t, got.Issues["LEGION-209"].Assignments), []string{"memory", "review-depth", "plan-length", "dropped"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the child serves %v, want %v: its tree's rows and its own, in the file's order", got, want)
	}
}
