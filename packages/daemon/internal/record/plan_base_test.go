package record

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/plan"
)

// baseTask is a task of the plans the tests of a task's base read: its id, the ids it needs, the
// branch its first start gave it ("" for the issue's own) and the role of each of its steps.
type baseTask struct {
	id     string
	needs  []string
	branch string
	roles  []string
}

// basePlan is a plan of planIssue at generation 1 holding tasks, each running, each step typed as
// Legion's own roles type it (plan.BuiltinRoles).
func basePlan(tasks ...baseTask) StoredPlan {
	roles := plan.BuiltinRoles()
	stored := StoredPlan{Version: PlanVersion{Issue: planIssue, Generation: 1, Version: 1}, Steps: map[string][]PlanStep{}}
	for _, task := range tasks {
		stored.Tasks = append(stored.Tasks, PlanTask{Issue: planIssue, Generation: 1, Task: task.id, Needs: task.needs, Branch: task.branch, State: TaskRunning})
		for i, role := range task.roles {
			stored.Steps[task.id] = append(stored.Steps[task.id], PlanStep{Issue: planIssue, Generation: 1, Task: task.id, Position: i + 1, Role: role,
				Type: roles[role].Type})
		}
	}
	return stored
}

func TestTheBaseOfEveryTaskIsTheIssuesDefaultBranch(t *testing.T) {
	issue := Issue{Key: planIssue, DefaultBranch: "release/v7"}
	stored := basePlan(
		baseTask{"a", nil, "", []string{"implementer", "reviewer"}},
		baseTask{"b", nil, "legion/LEGION-208.b", []string{"implementer", "reviewer"}},
		baseTask{"c", []string{"b"}, "legion/LEGION-208.c", []string{"implementer", "reviewer"}},
		baseTask{"d", []string{"a", "c"}, "legion/LEGION-208.d", []string{"implementer", "reviewer"}},
		baseTask{"e", []string{"d", "r"}, "legion/LEGION-208.e", []string{"tester"}},
		baseTask{"r", []string{"d"}, "legion/LEGION-208.r", []string{"reviewer"}})
	for _, task := range []string{"a", "b", "c", "d", "e", "r"} {
		if base, err := stored.BaseOf(issue, task); err != nil || base != "release/v7" {
			t.Errorf("BaseOf(%s) = %q, %v, want release/v7", task, base, err)
		}
	}

	one := basePlan(baseTask{"a", nil, "", []string{"implementer", "reviewer"}})
	if base, err := one.BaseOf(issue, "a"); err != nil || base != "release/v7" {
		t.Errorf("BaseOf(a) of a plan of one task = %q, %v, want release/v7", base, err)
	}
}

func TestBaseOfNeedsTheTaskButNotItsDependencies(t *testing.T) {
	issue := Issue{Key: planIssue, DefaultBranch: "release/v7"}
	stored := basePlan(
		baseTask{"a", nil, "", []string{"implementer"}},
		baseTask{"c", []string{"b"}, "legion/LEGION-208.c", []string{"implementer"}},
		baseTask{"z", []string{"c"}, "legion/LEGION-208.z", []string{"implementer"}})
	if base, err := stored.BaseOf(issue, "x"); err == nil || !strings.Contains(err.Error(), "task x") {
		t.Errorf("BaseOf(x) = %q, %v, want an error naming task x", base, err)
	}
	if base, err := stored.BaseOf(issue, "c"); err != nil || base != "release/v7" {
		t.Errorf("BaseOf(c) without its dependency b = %q, %v, want release/v7", base, err)
	}
}
