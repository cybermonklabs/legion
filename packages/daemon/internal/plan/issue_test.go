package plan

import (
	"slices"
	"testing"
)

// The control keeps the staged binding refusal, so the plan cannot use its child's architect.
func TestQualifiedWorkflowBindingsUseTheChildsArchitectByDefault(t *testing.T) {
	t.Parallel()
	const document = "dispatch://ACME-1/artifact/plan-md"
	blocks := []Block{{ID: "child", Type: TaskBlockType, Text: "Use the child workflow.", Attributes: map[string]string{"issue": "dispatch://ACME-2"}}}
	read, err := FromBlocks("plan-1", document, 1, blocks)
	if err != nil {
		t.Fatal(err)
	}
	if len(read.Tasks) != 1 || read.Tasks[0].IssueRef != "dispatch://ACME-2" {
		t.Fatalf("qualified task = %+v", read.Tasks)
	}
	child := read.Tasks[0]
	if got := child.SubWorkflowChild(); got != "ACME-2" {
		t.Errorf("SubWorkflowChild = %q, want ACME-2", got)
	}
	if got := child.SubOwnerRole(); got != "architect" {
		t.Errorf("SubOwnerRole = %q, want architect", got)
	}
	if got := StepsOf(child, DefaultSteps()); len(got) != 0 {
		t.Errorf("StepsOf the bound workflow = %+v, want no local steps", got)
	}
	if got := Merging(read.Tasks, func(t Task) bool { return taskImplements(t, builtin.Roles) }); !slices.Equal(got, []string{"child"}) {
		t.Errorf("Merging = %q, want [child]", got)
	}
	if got := Refusals(read, builtin); len(got) != 0 {
		t.Fatalf("Refusals without an explicit owner = %+v, want none", got)
	}
	blocks[0].Attributes["owner"] = "planner"
	bound, err := FromBlocks("plan-1", document, 1, blocks)
	if err != nil {
		t.Fatal(err)
	}
	if got := bound.Tasks[0].SubOwnerRole(); got != "planner" {
		t.Errorf("SubOwnerRole with an explicit role = %q, want planner", got)
	}
	if got := Refusals(bound, builtin); len(got) != 0 {
		t.Fatalf("Refusals with an owner = %+v, want none", got)
	}
	delete(blocks[0].Attributes, "owner")
	after := read.Tasks[0]
	after.IssueRef = "dispatch://ACME-3"
	_, changes := CompareTasks(read, Plan{Tasks: []Task{after}}, nil)
	if !slices.Equal(changes.Changed, []string{"child"}) {
		t.Fatalf("changed = %v", changes.Changed)
	}
	if RunningChange(read, Plan{Tasks: []Task{after}}, "child") == nil {
		t.Fatal("changed a running task's workflow")
	}

	blocks = append([]Block{{ID: "top", Type: TaskBlockType, Text: "Build."}}, blocks...)
	blocks[1].Attributes["parent"] = document + "#b-top"
	read, err = FromBlocks("plan-1", document, 1, blocks)
	if err != nil {
		t.Fatal(err)
	}
	if len(read.Elements) != 1 || read.Elements[0].IssueRef != "dispatch://ACME-2" || !slices.Contains(read.Elements[0].Names, "issue") {
		t.Fatalf("element lost its binding: %+v", read.Elements)
	}
	if len(Validate(read, Deployment{})) == 0 {
		t.Fatal("an element's binding was silently ignored")
	}
	for _, value := range []string{"ACME-2", "dispatch://ACME-2/spec", "dispatch://ACME-2/", "dispatch://acme-2"} {
		blocks[1].Attributes["issue"] = value
		if _, err := FromBlocks("plan-1", document, 1, blocks); err == nil {
			t.Errorf("accepted noncanonical binding %q", value)
		}
	}
}

// The control keeps the inline-part refusal. It rejects this plan instead of
// running f1 in the parent's plan with only its declared needs.
func TestTasksUnderABoundWorkflowStayInTheParentsPlan(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, owner string
		before      bool
	}{
		{"before a binding with its default owner", "", true},
		{"after a binding with an explicit owner", "architect", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := Block{ID: "f", Type: TaskBlockType, Attributes: map[string]string{"issue": "dispatch://ACME-2"}}
			if tc.owner != "" {
				f.Attributes["owner"] = tc.owner
			}
			part := withParent(stepsNeeding("f1", "implementer reviewer"), "f")
			var needs []string
			if tc.before {
				f.Attributes["needs"] = needWord("f1")
			} else {
				part.Attributes["needs"] = needWord("f")
				needs = []string{"f"}
			}
			p := planOf(t, 1, f, part, stepsNeeding("h", "implementer reviewer acceptance:owner", "f", "f1"))
			if got := Refusals(p, builtin); len(got) != 0 {
				t.Fatalf("Refusals = %+v, want none", got)
			}
			if len(p.Tasks) != 3 || len(p.Elements) != 0 {
				t.Fatalf("tasks = %+v, elements = %+v; want three tasks and no elements", p.Tasks, p.Elements)
			}
			got := p.Tasks[1]
			if got.ID != "f1" || got.PartOf != "" || got.ParentRef != needWord("f") ||
				got.SubWorkflowChild() != "" || !slices.Equal(got.Needs, needs) {
				t.Fatalf("nested block = %+v, want an ordinary task f1 with parent reference to f and needs %q", got, needs)
			}
		})
	}
}
