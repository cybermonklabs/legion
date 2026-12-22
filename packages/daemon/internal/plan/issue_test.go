package plan

import (
	"slices"
	"testing"
)

// The control keeps the staged binding refusal: it rejects the bound owner and fails to
// tell the ownerless task which role it must supply.
func TestQualifiedWorkflowBindingsRequireASubOwner(t *testing.T) {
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
	refused := Supported(read, Deployment{})
	want := Refusal{Task: "child", Reason: "task child binds workflow dispatch://ACME-2 but names no owner; a bound workflow needs a sub-owner."}
	if len(refused) != 1 || refused[0] != want {
		t.Fatalf("Supported without owner = %+v, want %+v", refused, want)
	}
	blocks[0].Attributes["owner"] = "architect"
	bound, err := FromBlocks("plan-1", document, 1, blocks)
	if err != nil {
		t.Fatal(err)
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

// The control permits inline parts for any owner task, so the local plan could start work
// that only the bound child's plan can define.
func TestABoundWorkflowCannotDefineInlineParts(t *testing.T) {
	t.Parallel()
	f := under("f", "", "architect")
	f.Attributes["issue"] = "dispatch://ACME-2"
	p := planOf(t, 1, f, under("f1", "f", ""))
	want := Refusal{Task: "f1", Reason: "task f1 is an inline part of task f, which binds workflow dispatch://ACME-2; the bound workflow defines its own parts."}
	if got := Refusals(p, builtin); len(got) != 1 || got[0] != want {
		t.Fatalf("Refusals = %+v, want %+v", got, want)
	}
}
