package record

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// The statuses the recorded walk of the ancestor stop reads (outOfWorkflowSQL, a constant the
// inventory of claims reads can read) are OutOfWorkflowStatuses, in its order: a status added to or
// taken from the list without the constant fails here.
func TestOutOfWorkflowSQLIsTheList(t *testing.T) {
	t.Parallel()
	if want := "'" + strings.Join(OutOfWorkflowStatuses, "', '") + "'"; outOfWorkflowSQL != want {
		t.Fatalf("outOfWorkflowSQL is %s, want %s, OutOfWorkflowStatuses as SQL text literals", outOfWorkflowSQL, want)
	}
}

// treeIssue is one issue of the tree model's state (Cores/Tree/Cases.lean): its status, its
// parent ("" for a root), whether it carries the legion label itself, and its project.
type treeIssue struct {
	status, parent string
	label          bool
	project        string
}

// treeState is a state of the tree model with the projects the deployment runs.
type treeState struct {
	issues map[string]treeIssue
	runs   []string
}

func (s treeState) clone() treeState {
	return treeState{issues: maps.Clone(s.issues), runs: s.runs}
}

// labelled is whether key carries the legion label as Dispatch reads it: on itself, or on an
// issue of its own project above it with no issue of another project between.
func (s treeState) labelled(key string) bool {
	issue := s.issues[key]
	if issue.label {
		return true
	}
	parent, found := s.issues[issue.parent]
	return found && parent.project == issue.project && s.labelled(issue.parent)
}

// chain is key's ancestors, parent first, as Dispatch's ancestor_states shows them.
func (s treeState) chain(key string) []AncestorState {
	var chain []AncestorState
	for parent := s.issues[key].parent; parent != ""; parent = s.issues[parent].parent {
		above := s.issues[parent]
		chain = append(chain, AncestorState{Key: parent, Project: above.project, Held: HoldStatus(above.status), Labelled: s.labelled(parent)})
	}
	return chain
}

// runnable is the model's Runnable over the daemon's split: the issue is in the workflow and of a
// project the deployment runs, stops nothing itself (held, or unlabelled in a run project), and
// no ancestor stops it (ChainStops).
func (s treeState) runnable(key string) bool {
	issue := s.issues[key]
	runs := func(project string) bool { return slices.Contains(s.runs, project) }
	working := !OutOfWorkflow(issue.status) && runs(issue.project)
	stopsItself := HoldStatus(issue.status) || (runs(issue.project) && !s.labelled(key))
	return working && !stopsItself && !ChainStops(s.chain(key), runs)
}

// sami is Cases.lean's `sami` on origin/infra-6532/tree-model 4dcbc43ec971: project 1 is run and
// project 3 (SAMI-1's) is not, whatever Dispatch lists. 50 is an unlabelled SAMI-1 epic above
// Legion root 51 and its child 52; 53 a held SAMI-1 epic above 54; 55 an unlabelled issue of project
// 1 above 56; 57 a labelled issue of project 3; 60 a held issue of project 1 above unlabelled SAMI-1
// issue 61 above 62; 63 an unlabelled issue of project 1 above labelled SAMI-1 issue 64 above 65.
func sami() treeState {
	return treeState{runs: []string{"1"}, issues: map[string]treeIssue{
		"50": {"todo", "", false, "3"},
		"51": {"todo", "50", true, "1"},
		"52": {"todo", "51", true, "1"},
		"53": {"backlog", "", false, "3"},
		"54": {"todo", "53", true, "1"},
		"55": {"todo", "", false, "1"},
		"56": {"todo", "55", true, "1"},
		"57": {"todo", "", true, "3"},
		"60": {"backlog", "", true, "1"},
		"61": {"todo", "60", false, "3"},
		"62": {"todo", "61", true, "1"},
		"63": {"todo", "", false, "1"},
		"64": {"todo", "63", true, "3"},
		"65": {"todo", "64", true, "1"},
	}}
}

// Rule 2 over Dispatch's chain is the tree model's (Cases.lean, "Rule 2 and the projects the
// deployment runs"): the SAMI-1 epic's missing label is never read, so 51 and 52 run; a held epic
// of any project stops what is below it (54); a missing label in a run project stops what is below
// it (56); an issue of a project the deployment does not run never runs (57); and a stop above a
// SAMI-1 issue still reaches the work below it (62, 65). A reading that took Dispatch's listed
// projects for the run ones (project 3 listed, project 1 not) fails 51, 56 and 65.
func TestChainStopsIsTheTreeModelsRuleTwo(t *testing.T) {
	t.Parallel()
	state := sami()
	for key, want := range map[string]bool{"51": true, "52": true, "54": false, "56": false, "57": false, "62": false, "65": false} {
		if got := state.runnable(key); got != want {
			t.Errorf("sami: runnable(%s) = %t, want %t (chain %+v)", key, got, want, state.chain(key))
		}
	}
	listed := state.clone()
	listed.runs = []string{"3"}
	if listed.runnable("51") && !listed.runnable("56") && !listed.runnable("65") {
		t.Error("a reading that runs the listed project 3 and not project 1 passes the cases; the cases cannot tell runs from listed")
	}
}

// The model's engine rows over sami: the return of 60 starts 62 and the label on 63 starts 65; a
// label write on the SAMI-1 epic 50 stops and starts nothing; the epic's hold stops 51 and 52 with
// no status change and its return restarts them; and the label taken off Legion root 51, in a run
// project, stops it and 52.
func TestChainStopsFollowsTheTreeModelsEngineRows(t *testing.T) {
	t.Parallel()
	set := func(s treeState, key string, edit func(*treeIssue)) treeState {
		next := s.clone()
		issue := next.issues[key]
		edit(&issue)
		next.issues[key] = issue
		return next
	}
	status := func(st string) func(*treeIssue) { return func(i *treeIssue) { i.status = st } }
	label := func(on bool) func(*treeIssue) { return func(i *treeIssue) { i.label = on } }
	for _, tc := range []struct {
		name  string
		after treeState
		want  map[string]bool
	}{
		{"setStatus 60 todo", set(sami(), "60", status("todo")), map[string]bool{"62": true}},
		{"setLabel 63 true", set(sami(), "63", label(true)), map[string]bool{"65": true}},
		{"setLabel 50 true", set(sami(), "50", label(true)), map[string]bool{"51": true, "52": true}},
		{"setLabel 50 true then false", set(set(sami(), "50", label(true)), "50", label(false)), map[string]bool{"51": true, "52": true}},
		{"setStatus 50 backlog", set(sami(), "50", status("backlog")), map[string]bool{"51": false, "52": false}},
		{"setStatus 50 backlog then todo", set(set(sami(), "50", status("backlog")), "50", status("todo")), map[string]bool{"51": true, "52": true}},
		{"setLabel 51 false", set(sami(), "51", label(false)), map[string]bool{"51": false, "52": false}},
	} {
		for key, want := range tc.want {
			if got := tc.after.runnable(key); got != want {
				t.Errorf("%s: runnable(%s) = %t, want %t (chain %s)", tc.name, key, got, want, chainText(tc.after.chain(key)))
			}
		}
	}
	if held := set(sami(), "50", status("backlog")); held.issues["52"].status != "todo" {
		t.Errorf("the epic's hold moved 52 to %s, want todo kept", held.issues["52"].status)
	}
}

func chainText(chain []AncestorState) string {
	parts := make([]string, 0, len(chain))
	for _, above := range chain {
		parts = append(parts, above.Key+"/"+above.Project)
	}
	return strings.Join(parts, " > ")
}

// The tree model's agents cases (Cases.lean: `good` agents, `today` agents), in the daemon's terms.
// The model's "agent" is a phase worker of an open step: the daemon always has an architect for a
// runnable root, so the model's "no agent" means no phase worker. good's issue 1 is a repaired
// parent, in_progress with no plan task of its own while its child 2 works: it is runnable (no
// ancestor stops it) and stands at awaiting_children, which keeps no slot and runs no phase worker.
// today's issue 2 has open steps: it is runnable, keeps a slot where it stands, and the worker of
// the step that stands now (implementing's) runs.
func TestTheTreeModelsAgentsCasesInTheDaemonsTerms(t *testing.T) {
	t.Parallel()
	rootKey := "LEGION-1"
	root := Issue{Key: rootKey, Tree: rootKey, Phase: phase.AwaitingChildren, Generation: 1, Status: "in_progress", HandedOver: true}
	child := Issue{Key: "LEGION-2", Tree: rootKey, Parent: &rootKey, Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	runs := func(project string) bool { return project == "LEGION" }
	if ChainStops(nil, runs) || ChainStops([]AncestorState{{Key: rootKey, Project: "LEGION", Labelled: true}}, runs) {
		t.Fatal("an ancestor stops good's issue 1 or today's issue 2, want both runnable")
	}
	if MainRule.NeedsSlot(root, root, true) || MainRule.PhaseKeepsSlot(StandsAt(root)) {
		t.Errorf("good's issue 1 at %s keeps a slot, want none: a parent with no open step of its own holds no slot and runs no phase worker", StandsAt(root))
	}
	if !MainRule.NeedsSlot(child, root, true) || StandsAt(child) != phase.Implementing {
		t.Errorf("today's issue 2 at %s keeps no slot, want one, with the worker of the step that stands now", StandsAt(child))
	}
}
