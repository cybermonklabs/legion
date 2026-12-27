package plan

import (
	"slices"
	"testing"
)

func TestLessImplementationKeepsTheOtherStepsInOrder(t *testing.T) {
	t.Parallel()
	steps := oneTask("a", "planner implementer:x checker tester:read reviewer acceptance:owner").Tasks[0].Steps
	roles := withRole("checker", TypeImplementation).Roles
	want := []Step{{Role: "planner"}, {Role: "tester", Key: "read"}, {Role: "reviewer"}, {Role: "acceptance", Key: "owner"}}
	original := slices.Clone(steps)
	if got := LessImplementation(steps, roles); !slices.Equal(got, want) || !slices.Equal(steps, original) {
		t.Fatalf("LessImplementation = %v, want %v and the original steps unchanged, got %v", got, want, steps)
	}
}

func TestAPlanTakesPullRequestWorkWithOwnerAcceptanceAlone(t *testing.T) {
	t.Parallel()
	p := planOf(t, 1, Block{ID: "a", Type: TaskBlockType, Attributes: map[string]string{
		"pull_request": "acme/widgets#41", "steps": "acceptance:owner",
	}})
	if got := Refusals(p, builtin); len(got) != 0 {
		t.Errorf("Refusals = %v, want the plan to be taken", got)
	}
	if got := PullRequestRefusals(p, "acme/widgets", ""); len(got) != 0 {
		t.Errorf("PullRequestRefusals = %v, want the plan to be taken", got)
	}
	if got, want := p.Tasks[0].Steps, []Step{{Role: "acceptance", Key: "owner"}}; !slices.Equal(got, want) {
		t.Errorf("steps = %v, want %v with no implicit attester", got, want)
	}
}
