package record

import (
	"errors"
	"strings"
	"testing"
)

// The owner of a task is the architect that owns its issue (OwnerClaim): for each task of the top
// level of a plan, the plan's one task among them, and for the task of a run with no plan rows,
// which walks the default steps. architect stands for the end of the reader's owner walk, the
// issue's own architect or one above it, and the answer is that claim as given. The owner of a part
// of task f is the sub-owner of f, whose claim this release does not spell: OwnerClaim answers no
// claim and ErrPartOwnerUnnamed, naming the part and f, so no reader tells the architect what is
// the sub-owner's. A task the plan does not hold is an error too, naming it.
//
// The faults are a part answered with the architect, which would hand the sub-owner's work to the
// issue's owner, and a task outside the plan answered with anyone. The control is an OwnerClaim
// that answers architect for every task: the part's row and the missing task's fail.
func TestTheOwnerOfATaskIsTheArchitectOfItsIssue(t *testing.T) {
	const architect = "legion-legion-legion-209-architect"
	tasks := func(tasks ...PlanTask) *StoredPlan {
		for i := range tasks {
			tasks[i].Issue, tasks[i].Generation = "LEGION-210", 1
		}
		return &StoredPlan{Version: PlanVersion{Issue: "LEGION-210", Generation: 1, Version: 1, Source: PlanSourceOwner}, Tasks: tasks}
	}
	withParts := tasks(PlanTask{Task: "f", OwnerRole: "architect"}, PlanTask{Task: "f1", PartOf: "f"}, PlanTask{Task: "h", Needs: []string{"f"}})
	for _, tc := range []struct {
		name string
		run  *StoredPlan
		task string
	}{
		{name: "a run with no plan rows", run: nil, task: "default"},
		{name: "the one task of a plan", run: tasks(PlanTask{Task: "a"}), task: "a"},
		{name: "the default task of a default plan", run: tasks(PlanTask{Task: "default", StepsByDefault: true}), task: "default"},
		{name: "a task of the top level with a sub-owner", run: withParts, task: "f"},
		{name: "a task of the top level beside a task with parts", run: withParts, task: "h"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := OwnerClaim(architect, tc.run, tc.task); err != nil || got != architect {
				t.Fatalf("the owner of task %s = %q, %v; want the architect that owns its issue, %s", tc.task, got, err, architect)
			}
		})
	}

	got, err := OwnerClaim(architect, withParts, "f1")
	if !errors.Is(err, ErrPartOwnerUnnamed) || got != "" || !strings.Contains(err.Error(), "f1") || !strings.Contains(err.Error(), "task f ") {
		t.Fatalf("the owner of the part f1 of task f = %q, %v; want no claim and ErrPartOwnerUnnamed, naming f1 and f", got, err)
	}
	got, err = OwnerClaim(architect, withParts, "g")
	if err == nil || errors.Is(err, ErrPartOwnerUnnamed) || got != "" || !strings.Contains(err.Error(), "task g") {
		t.Fatalf("the owner of task g, which the plan does not hold = %q, %v; want no claim and an error naming g", got, err)
	}
}
