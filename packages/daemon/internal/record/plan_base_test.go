package record

import (
	"strings"
	"testing"
	"reflect"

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

// The base of each task's pull request. A and B need nothing, C needs B, D needs A and C, and E,
// `tester` alone, needs D and r; r, `reviewer` alone, needs D. So E is the one task no task needs,
// the task that merges, and r is a task with a need and no step of the type implementation that does
// not merge. A, B and E are based on the default branch: two tasks that need none and the task that
// merges. C is based on its one need's branch, B's. D, which needs two tasks, is based on its join
// branch, its own branch and claim.JoinBranchSuffix, where the work of both is joined. r is based on
// the default branch: its pull request shows the joined work of its needs, which its review reads.
// The one task of a plan of one is based on the default branch.
//
// The fault it catches is D's pull request against A's branch, which shows C's work as D's (its
// control: BaseOf answering the first need's branch).
func TestTheBaseOfATask(t *testing.T) {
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

// The base of a task the plan does not hold, and of a task with one need the plan does not hold, is
// an error naming it, never the default branch: plan.Validate refuses such a plan, so a plan that
// holds one is a defect, and the default branch would be a silent wrong base. Of A, which needs
// nothing, C, which needs B, and z, which needs C, the base of x is an error naming x, and the base
// of C, whose one need B the plan does not hold, an error naming B.
//
// The fault it catches is a wrong base answered with no error (its control: BaseOf answering the
// default branch for both, as it did).
func TestTheBaseOfATaskOrANeedThePlanDoesNotHoldIsAnError(t *testing.T) {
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

func TestNestedPartsInheritEachContainingOwnersNeeds(t *testing.T) {
	t.Parallel()
	p := basePlan(
		baseTask{"a", nil, "branch-a", []string{"implementer"}},
		baseTask{"b", nil, "branch-b", []string{"implementer"}},
		baseTask{"c", nil, "branch-c", []string{"implementer"}},
		baseTask{"outer", []string{"a"}, "", nil},
		baseTask{"inner", []string{"b"}, "", nil},
		baseTask{"part", []string{"c"}, "branch-part", []string{"implementer"}},
		baseTask{"review", []string{"a"}, "", []string{"tester"}},
		baseTask{"next", []string{"part"}, "", []string{"implementer"}},
	)
	for i := range p.Tasks {
		switch p.Tasks[i].Task {
		case "a", "b", "c":
			p.Tasks[i].State = TaskPassed
			p.Tasks[i].PassedHead = "head-" + p.Tasks[i].Task
		case "inner":
			p.Tasks[i].PartOf = "outer"
		case "part", "review":
			p.Tasks[i].PartOf = "inner"
		}
		if p.Tasks[i].Task == "review" {
			p.Tasks[i].Attests = []string{"a"}
		}
	}
	p.TaskAttestations = true
	heads, ready := p.JoinInputs("part")
	if !ready || !reflect.DeepEqual(heads, map[string]string{"a": "head-a", "b": "head-b", "c": "head-c"}) {
		t.Fatalf("nested part's join inputs = %v, ready %v, want all three inherited and direct heads", heads, ready)
	}
	if base, err := p.BaseOf(Issue{Key: planIssue, DefaultBranch: "main"}, "part"); err != nil || base != "branch-part.join" {
		t.Fatalf("nested part's base = %q, %v, want its join branch", base, err)
	}
	part, _ := p.TaskOf("part")
	if !reflect.DeepEqual(part.Needs, []string{"c"}) {
		t.Fatalf("the declared needs changed to %v, want only c", part.Needs)
	}
	if got := p.AttestedInputs("review", 1); !reflect.DeepEqual(got, []string{"a"}) {
		t.Fatalf("explicit attestation = %v, want only a, not inherited join inputs", got)
	}
}
