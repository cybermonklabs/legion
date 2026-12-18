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

// A task that needs a task that merges by itself bases its pull request on that need's branch while
// the need is unmerged, and on the default branch once the need's merge landed, the need done at it
// (R12): A says it merges and b needs A, so b, which no task needs, merges too; t needs A and c needs
// t, so t merges by nothing of its own. While A runs, b and t are based on A's branch, so neither's
// pull request shows A's work as its own; once A is done, both are based on the default branch. A
// task with two such needs unmerged, x needing A and B, each saying it merges, is based on the
// default branch, since no one branch holds both: its pull request shows their work until they land.
//
// The fault it catches is a task that merges based on the default branch while a need of it is
// unmerged, under which b's pull request shows A's work, and a base that stays on a merged need's
// branch (its controls: BaseOf of the release before, under which b's base while A runs is main and
// t's once A is done is A's branch).
func TestTheBaseOfATaskThatNeedsATaskThatMergesByItself(t *testing.T) {
	issue := Issue{Key: planIssue, DefaultBranch: "main"}
	for _, aState := range []TaskState{TaskRunning, TaskDone} {
		stored := basePlan(
			baseTask{"a", nil, "legion/LEGION-208.a", []string{"implementer", "reviewer"}},
			baseTask{"b", []string{"a"}, "legion/LEGION-208.b", []string{"implementer", "reviewer"}},
			baseTask{"c", []string{"t"}, "legion/LEGION-208.c", []string{"implementer"}},
			baseTask{"t", []string{"a"}, "legion/LEGION-208.t", []string{"implementer", "reviewer"}},
			baseTask{"u", nil, "legion/LEGION-208.u", []string{"implementer"}},
			baseTask{"x", []string{"a", "u"}, "legion/LEGION-208.x", []string{"implementer"}})
		for i := range stored.Tasks {
			switch stored.Tasks[i].Task {
			case "a":
				stored.Tasks[i].Merges, stored.Tasks[i].State = true, aState
			case "u":
				stored.Tasks[i].Merges = true
			}
		}
		want := map[string]string{"b": "legion/LEGION-208.a", "t": "legion/LEGION-208.a", "x": "main"}
		if aState == TaskDone {
			want = map[string]string{"b": "main", "t": "main", "x": "legion/LEGION-208.u"}
		}
		for _, task := range []string{"b", "t", "x"} {
			if base, err := stored.BaseOf(issue, task); err != nil || base != want[task] {
				t.Errorf("with a %s, BaseOf(%s) = %s, %v, want %s", aState, task, base, err, want[task])
			}
		}
	}
}
