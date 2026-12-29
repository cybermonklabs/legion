package plan

import (
	"slices"
	"strings"
	"testing"
)

func TestQualifiedWorkflowBindingsAreReadButNeverExecuted(t *testing.T) {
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
	if len(refused) != 1 || !strings.Contains(refused[0].Reason, "dispatch://ACME-2") {
		t.Fatalf("unsupported binding = %+v", refused)
	}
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
