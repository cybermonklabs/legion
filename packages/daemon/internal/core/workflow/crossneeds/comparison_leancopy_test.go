//go:build leancopy

package crossneeds

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const leanModel = "797d719a245a2058eaa4aef43dd2b67354631976"

// TestCrossNeedsAgreesWithLean runs the verified standalone model against actual Go answers.
// LEGION_CROSS_NEEDS_LEAN_TREE names a Git checkout containing leanModel; if unset, the Go
// checkout must contain the commit. The pinned Lean toolchain must be on PATH. No proof source
// is read from a mutable worktree, and the test makes no network request.
func TestCrossNeedsAgreesWithLean(t *testing.T) {
	t.Parallel()
	scratch := compileCrossNeeds(t)
	var cases leanCases
	fence := compareReadiness(&cases)
	compareComposition(&cases)
	if len(cases) == 0 {
		t.Fatal("no Go/Lean comparisons were generated")
	}
	name := filepath.Join(scratch, "Compare.lean")
	program := `import Cores.Workflow.CrossNeeds
open Workflow.CrossNeeds

def main (args : List String) : IO Unit := do
  let cases : List (String × Bool) := if args == ["control"] then [` +
		leanAssertion("stale-ticket/control", fence, "true") + `] else [
  ` + strings.Join(cases, ",\n  ") + `
  ]
  for (name, agrees) in cases do
    unless agrees do
      throw (IO.userError ("Go disagrees with Lean: " ++ name))
  IO.println s!"CrossNeeds compared {cases.length} cases"
`
	if err := os.WriteFile(name, []byte(program), 0600); err != nil {
		t.Fatal(err)
	}
	control, err := leanCommand(scratch, "--run", name, "control").CombinedOutput()
	if err == nil || !strings.Contains(string(control), "Go disagrees with Lean: stale-ticket/control") {
		t.Fatalf("the stale-ticket control did not catch a start without fresh input evidence: %v\n%s", err, control)
	}
	out, err := leanCommand(scratch, "--run", name).CombinedOutput()
	want := fmt.Sprintf("CrossNeeds compared %d cases", len(cases))
	if err != nil || strings.TrimSpace(string(out)) != want {
		t.Fatalf("Go/Lean comparison at %s: %v\n%s", leanModel, err, out)
	}
	t.Logf("%s at %s; stale-ticket control failed as expected", want, leanModel)
}

func compileCrossNeeds(t *testing.T) string {
	t.Helper()
	checkout := os.Getenv("LEGION_CROSS_NEEDS_LEAN_TREE")
	if checkout == "" {
		checkout = "."
	}
	scratch := t.TempDir()
	const root = "packages/daemon/internal/core/lean/"
	for _, module := range []string{"Cores/Workflow/CrossNeeds/Readiness", "Cores/Workflow/CrossNeeds/WaitGraph", "Cores/Workflow/CrossNeeds"} {
		src, err := exec.Command("git", "-C", checkout, "show", leanModel+":"+root+module+".lean").CombinedOutput()
		if err != nil {
			t.Fatalf("read %s at %s: %v\n%s", module, leanModel, err, src)
		}
		base := filepath.Join(scratch, module)
		if err := os.MkdirAll(filepath.Dir(base), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(base+".lean", src, 0600); err != nil {
			t.Fatal(err)
		}
		if out, err := leanCommand(scratch, "-o", base+".olean", base+".lean").CombinedOutput(); err != nil {
			t.Fatalf("compile %s at %s: %v\n%s", module, leanModel, err, out)
		}
	}
	return scratch
}

func leanCommand(root string, args ...string) *exec.Cmd {
	cmd := exec.Command("lean", args...)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "LEAN_PATH="+root)
	return cmd
}

type leanCases []string

func leanAssertion(name, expression, goAnswer string) string {
	return "(" + lcText(name) + ", (" + expression + ") == (" + goAnswer + "))"
}

func (c *leanCases) add(name, expression, goAnswer string) {
	*c = append(*c, leanAssertion(name, expression, goAnswer))
}

func compareReadiness(c *leanCases) string {
	a := selected("ACME-1", "build")
	b := selected("ACME-2", "build")
	local := selected("ACME-3", "input")
	pass := FinalPass{Revision: "b-current", Attempt: 4}
	source := TaskFacts{Selected: b, Availability: Active, Repository: "owner/lib", WorkRevision: "b-current",
		FinalAttempt: 4, LastPass: &pass, OwnMerge: true}
	another := TaskFacts{Selected: local, Availability: Active, Repository: "owner/app", WorkRevision: "b-current", LastPass: &FinalPass{Revision: "b-current"}}
	consumer := Task{Selected: a, Repository: "owner/app", Needs: []SelectedRef{local, b}, Attests: []TaskRef{b.Task}}
	wrongIssue, stale, oldSelection, inaccessible, merged := source, source, source, source, source
	wrongIssue.Selected = a
	stale.FinalAttempt++
	oldSelection.Selected.Selection.Version--
	inaccessible.Availability = Inaccessible
	merged.MainMerge = &MainMerge{ProofRevision: "b-current", ContainingRevision: "main"}
	ordinary := consumer
	ordinary.Attests = nil
	open := LocalGates{EnqueueOpen: true, FirstStartOpen: true}
	state := State{source, another}
	ticket, _ := Enqueue(state, consumer, open)
	for _, row := range []struct {
		name string
		s    State
		task Task
	}{
		{"current attester", state, consumer},
		{"same slug in another issue", State{wrongIssue, another}, consumer},
		{"changed final attempt", State{stale, another}, consumer},
		{"old row before selected row", State{oldSelection, source, another}, consumer},
		{"inaccessible", State{inaccessible, another}, consumer},
		{"ordinary consumer not merged", state, ordinary},
		{"ordinary consumer merged", State{merged, another}, ordinary},
		{"no needs", nil, Task{Selected: a, Repository: "owner/app"}},
	} {
		s, task := lcList(row.s, lcFact), lcTask(row.task)
		fact := selectedFacts(row.s, b)
		c.add(row.name+"/selectedFacts", lcCall("selectedFacts", s, lcSelected(b)), lcOptional(fact, lcFact))
		proof, ok := proveNeed(fact, row.task.Attests, b)
		c.add(row.name+"/proveNeed", lcCall("proveNeed", s, lcList(row.task.Attests, lcRef), lcSelected(b)), lcResult(proof, ok, lcProof))
		inputs, ok := NeedsDone(row.s, row.task)
		c.add(row.name+"/needsDone", lcCall("needsDone", s, task), lcResult(inputs, ok, lcInputs))
		q, ok := Enqueue(row.s, row.task, open)
		c.add(row.name+"/enqueue", lcCall("enqueue", s, task, lcGates(open)), lcResult(q, ok, lcTicket))
		c.add(row.name+"/firstStart", lcCall("firstStart", s, task, lcGates(open), lcTicket(ticket)), lcBool(FirstStart(row.s, row.task, open, ticket)))
	}
	c.add("same repository", lcCall("sameRepositoryInputs", lcText(consumer.Repository), lcInputs(ticket.Inputs)), lcInputs(SameRepositoryInputs(consumer.Repository, ticket.Inputs)))
	c.add("other repository", lcCall("otherRepositoryInputs", lcText(consumer.Repository), lcInputs(ticket.Inputs)), lcInputs(OtherRepositoryInputs(consumer.Repository, ticket.Inputs)))
	return lcCall("firstStart", lcList(State{stale, another}, lcFact), lcTask(consumer), lcGates(open), lcTicket(ticket))
}

func compareComposition(c *leanCases) {
	b := executable("ACME-1", "build")
	a := executable("ACME-2", "build")
	test := executable("ACME-3", "check")
	parent := executable("ACME-4", "owner")
	a.Needs, a.ExplicitMerge = []SelectedRef{b.Selected}, true
	b.ExplicitMerge = true
	test.Needs = []SelectedRef{a.Selected, b.Selected}
	test.Groups = [][]Report{{{ID: "setup"}}, {{ID: "test", Attests: []TaskRef{b.Selected.Task}}, {ID: "review"}}}
	parent.Groups, parent.Parts = nil, &[]TaskRef{a.Selected.Task}
	foreigner := test
	foreigner.Repository = "owner/foreign"
	otherVersion := b
	otherVersion.Selected.Selection.Version++
	defaultMerge := b
	defaultMerge.ExplicitMerge = false
	cycle := Composition{b, a, test}
	stored := StoredComposition{Selected: Composition{a, b}, Starts: []TaskRef{b.Selected.Task}}
	reverse := slices.Clone(cycle)
	slices.Reverse(reverse)
	for _, row := range []struct {
		name string
		plan Composition
	}{
		{"implicit attester cycle", cycle},
		{"cycle in reverse order", reverse},
		{"without attester", Composition{a, b}},
		{"selected child removed", Composition{a}},
		{"wrong selected version", Composition{a, otherVersion}},
		{"foreign attester", Composition{a, b, foreigner}},
		{"inherited needs", Composition{test, parent, a, b}},
		{"default without incoming need", Composition{defaultMerge}},
		{"default with qualified incoming need", Composition{a, defaultMerge}},
	} {
		p := lcList(row.plan, lcPlanTask)
		c.add(row.name+"/waitGraph", lcCall("waitGraph", p), lcList(WaitGraph(row.plan), lcWait))
		c.add(row.name+"/validate", lcCall("validate", p), lcValidation(Validate(row.plan)))
		c.add(row.name+"/activate", lcCall("activate", lcStored(stored), p), lcStored(Activate(stored, row.plan)))
		for i, task := range row.plan {
			key, t := fmt.Sprintf("%s/task-%d", row.name, i), lcPlanTask(task)
			c.add(key+"/toTask", lcCall("PlanTask.toTask", t), lcTask(task.ToTask()))
			c.add(key+"/mergesByItself", lcCall("mergesByItself", p, t), lcBool(MergesByItself(row.plan, task)))
			c.add(key+"/buildsOn", lcCall("buildsOn", p, lcRef(task.Selected.Task)), lcList(BuildsOn(row.plan, task.Selected.Task), lcRef))
		}
	}
}
