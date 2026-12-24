package record

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/plan"
)

type baseTask struct {
	id     string
	needs  []string
	branch string
	roles  []string
}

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

func TestTheBaseOfATask(t *testing.T) {
	t.Parallel()
	issue := Issue{Key: planIssue, DefaultBranch: "main"}
	stored := basePlan(
		baseTask{"a", nil, "", []string{"implementer", "reviewer"}},
		baseTask{"b", nil, "legion/LEGION-208.b", []string{"implementer", "reviewer"}},
		baseTask{"c", []string{"b"}, "legion/LEGION-208.c", []string{"implementer", "reviewer"}},
		baseTask{"d", []string{"a", "c"}, "legion/LEGION-208.d", []string{"implementer", "reviewer"}},
		baseTask{"e", []string{"d", "r"}, "legion/LEGION-208.e", []string{"tester"}},
		baseTask{"r", []string{"d"}, "legion/LEGION-208.r", []string{"reviewer"}})
	for _, tc := range []struct{ task, base string }{
		{"a", "main"},
		{"b", "main"},
		{"c", "legion/LEGION-208.b"},
		{"d", "legion/LEGION-208.d.join"},
		{"e", "main"},
		{"r", "main"},
	} {
		if base, err := stored.BaseOf(issue, tc.task); err != nil || base != tc.base {
			t.Errorf("BaseOf(%s) = %s, %v, want %s", tc.task, base, err, tc.base)
		}
	}

	one := basePlan(baseTask{"a", nil, "", []string{"implementer", "reviewer"}})
	if base, err := one.BaseOf(issue, "a"); err != nil || base != "main" {
		t.Errorf("BaseOf(a) of a plan of one task = %s, %v, want main", base, err)
	}
}

func TestTheBaseOfATaskOrANeedThePlanDoesNotHoldIsAnError(t *testing.T) {
	t.Parallel()
	issue := Issue{Key: planIssue, DefaultBranch: "main"}
	stored := basePlan(
		baseTask{"a", nil, "", []string{"implementer"}},
		baseTask{"c", []string{"b"}, "legion/LEGION-208.c", []string{"implementer"}},
		baseTask{"z", []string{"c"}, "legion/LEGION-208.z", []string{"implementer"}})
	for _, tc := range []struct{ task, names string }{
		{"x", "task x"},
		{"c", "needs b"},
	} {
		base, err := stored.BaseOf(issue, tc.task)
		if err == nil || !strings.Contains(err.Error(), tc.names) {
			t.Errorf("BaseOf(%s) = %q, %v, want an error naming %q", tc.task, base, err, tc.names)
		}
	}
}
