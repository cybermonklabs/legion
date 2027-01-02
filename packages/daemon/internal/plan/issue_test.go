package plan

import (
	"slices"
	"strings"
	"testing"
)

func TestQualifiedWorkflowBindingsAreNeverExecuted(t *testing.T) {
	t.Parallel()
	child := Task{ID: "child", IssueRef: "dispatch://ACME-2", Text: "Use the child workflow."}
	read := Plan{ArtifactID: "plan-1", Version: 1, Tasks: []Task{child}}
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

	read = Plan{ArtifactID: "plan-1", Version: 1, Tasks: []Task{{ID: "top", Text: "Build."}},
		Elements: []Element{{ID: "child", Of: "top", Under: "top", IssueRef: "dispatch://ACME-2", Names: []string{"issue"}}}}
	if len(Validate(read, Deployment{})) == 0 {
		t.Fatal("an element's binding was silently ignored")
	}
}
