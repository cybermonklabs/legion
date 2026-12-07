package record

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// ownerIssue is LEGION-210 of the project legion at generation 1, the issue of each run the tests
// of OwnerClaim and RunOwnerClaim read.
var ownerIssue = Issue{Key: "LEGION-210", Project: "legion", Generation: 1}

// ownerArchitect stands for the end of the reader's owner walk in the tests of RunOwnerClaim: the
// architect of LEGION-209, an issue above the run's own, LEGION-210.
const ownerArchitect claim.Token = "legion-legion-legion-209-architect"

// issueArchitect is the architect of LEGION-210 itself, the owner OwnerClaim names for each task of
// its top level by rule.
const issueArchitect claim.Token = "legion-legion-legion-210-architect"

// runOfTasks is the plan of LEGION-210's run at generation 1, holding tasks.
func runOfTasks(tasks ...PlanTask) *StoredPlan {
	for i := range tasks {
		tasks[i].Issue, tasks[i].Generation = "LEGION-210", 1
	}
	return &StoredPlan{Version: PlanVersion{Issue: "LEGION-210", Generation: 1, Version: 1, Source: PlanSourceOwner}, Tasks: tasks}
}

// The owner of a task of the top level is the architect of its issue by rule (OwnerClaim): for each
// task of the top level of a plan, the plan's one task among them and a task with a sub-owner, for
// a reader that acts for no one task, and for the task of a run with no plan rows, which walks the
// default steps. The answer is the issue's own architect, whatever architect runs now, as the
// start record of the acceptance names it. A task the plan does not hold is an error, naming it.
// The owner of a part is TestThePartsOwnerIsItsTasksSubOwner's.
//
// The fault is a task outside the plan answered with anyone. The control is an OwnerClaim that
// answers the architect for every task: the missing task's check fails.
func TestTheOwnerOfATaskIsTheArchitectOfItsIssue(t *testing.T) {
	withParts := runOfTasks(PlanTask{Task: "f", OwnerRole: "architect"}, PlanTask{Task: "f1", PartOf: "f"}, PlanTask{Task: "h", Needs: []string{"f"}})
	for _, tc := range []struct {
		name string
		run  *StoredPlan
		task string
	}{
		{name: "a run with no plan rows", run: nil, task: "default"},
		{name: "no one task of a run with no plan rows", run: nil, task: ""},
		{name: "the one task of a plan", run: runOfTasks(PlanTask{Task: "a"}), task: "a"},
		{name: "the default task of a default plan", run: runOfTasks(PlanTask{Task: "default", StepsByDefault: true}), task: "default"},
		{name: "a task of the top level with a sub-owner", run: withParts, task: "f"},
		{name: "a task of the top level beside a task with parts", run: withParts, task: "h"},
		{name: "no one task of a plan with parts", run: withParts, task: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := OwnerClaim(ownerIssue, tc.run, tc.task); err != nil || got != issueArchitect {
				t.Fatalf("the owner of task %q = %q, %v; want the architect of its issue, %s", tc.task, got, err, issueArchitect)
			}
		})
	}

	got, err := OwnerClaim(ownerIssue, withParts, "g")
	if err == nil || got != "" || !strings.Contains(err.Error(), "task g") {
		t.Fatalf("the owner of task g, which the plan does not hold = %q, %v; want no claim and an error naming g", got, err)
	}
}

// The owner of a part of task P is the sub-owner of P (OwnerClaim): the claim of the agent of P's
// sub-owner (plan.SubOwnerAgent) on the run's issue, LEGION-210, in that issue's project. Each part
// of P has that one owner. A part of a part is owned by the sub-owner of the part it stands under,
// and the agent of a task of a long id is named for its hash. An issue whose project spells no
// claim token gives no claim, and the answer is then an error naming the part and its task.
//
// The faults are a part answered with the architect, which would hand the sub-owner's work to the
// issue's owner, and a sub-owner's claim spelled on another issue. The control is an OwnerClaim
// that answers the architect for every task: each part's row fails.
func TestThePartsOwnerIsItsTasksSubOwner(t *testing.T) {
	const long = "a-task-id-of-forty-characters-0123456789"
	run := runOfTasks(PlanTask{Task: "f", OwnerRole: "architect"}, PlanTask{Task: "f1", PartOf: "f", OwnerRole: "planner"},
		PlanTask{Task: "f1a", PartOf: "f1"}, PlanTask{Task: "f2", PartOf: "f"}, PlanTask{Task: long, OwnerRole: "acceptance"},
		PlanTask{Task: "g1", PartOf: long}, PlanTask{Task: "h", Needs: []string{"f"}})
	for _, tc := range []struct {
		name, task string
		want       claim.Token
	}{
		{name: "a part of a task of the top level", task: "f1", want: "legion-legion-legion-210-sub-owner-f"},
		{name: "another part of that task", task: "f2", want: "legion-legion-legion-210-sub-owner-f"},
		{name: "a part of a part", task: "f1a", want: "legion-legion-legion-210-sub-owner-f1"},
		// The SHA-256 of the long id is d6796c45cce506c8….
		{name: "a part of a task of a long id", task: "g1", want: "legion-legion-legion-210-sub-owner-t-d6796c45cce5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := OwnerClaim(ownerIssue, run, tc.task); err != nil || got != tc.want {
				t.Fatalf("the owner of the part %s = %q, %v; want its task's sub-owner, %s", tc.task, got, err, tc.want)
			}
		})
	}

	noProject := ownerIssue
	noProject.Project = "--"
	got, err := OwnerClaim(noProject, run, "f1")
	if err == nil || got != "" || !strings.Contains(err.Error(), "part f1 of task f ") {
		t.Fatalf("the owner of the part f1 of an issue whose project spells no claim = %q, %v; want no claim and an error naming f1 and f", got, err)
	}
}

// RunOwnerClaim is the claim a reader reaches for the task it names, over the plan the store holds
// for the issue at its generation: on a stored plan of several tasks, one of them a part, the
// architect the reader's walk ended at for each task of the top level, the sub-owner of its task
// for the part (OwnerClaim), and that architect for "", a reader that acts for no one task. A
// generation with no plan rows answers the architect for its default task, and a task the plan
// does not hold is an error naming it.
//
// The fault is a reader of the owner's claim that infers the run's one task, which a plan of
// several tasks does not have. The control is RunOwnerClaim reading the plan's one task
// (StoredPlan.Task): every row on the plan fails with that read's error.
func TestTheRunsOwnerIsTheOwnerOfTheTaskItsReaderNames(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	run := runOfTasks(PlanTask{Task: "f", OwnerRole: "architect"}, PlanTask{Task: "f1", PartOf: "f"}, PlanTask{Task: "h", Needs: []string{"f"}})
	run.Version.GivenBy, run.Version.GivenAt = ownerArchitect, planGivenAt
	for i := range run.Tasks {
		run.Tasks[i].PlanVersion, run.Tasks[i].State = run.Version.Version, TaskWaiting
	}
	inTx(t, st, func(tx pgx.Tx) { putPlan(t, tx, run.Version, run.Tasks, nil) })

	for _, tc := range []struct {
		name       string
		generation uint64
		task       string
		want       claim.Token
	}{
		{name: "a task of the top level", generation: 1, task: "f", want: ownerArchitect},
		{name: "another task of the top level", generation: 1, task: "h", want: ownerArchitect},
		{name: "a part", generation: 1, task: "f1", want: "legion-legion-legion-210-sub-owner-f"},
		{name: "no one task", generation: 1, task: "", want: ownerArchitect},
		{name: "a run with no plan rows", generation: 2, task: "default", want: ownerArchitect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issue := ownerIssue
			issue.Generation = tc.generation
			inTx(t, st, func(tx pgx.Tx) {
				got, err := RunOwnerClaim(ctx, NewStore(), tx, issue, ownerArchitect, tc.task)
				if err != nil || got != tc.want {
					t.Fatalf("the owner of task %q of LEGION-210 at generation %d = %q, %v; want %s", tc.task, tc.generation, got, err, tc.want)
				}
			})
		})
	}

	inTx(t, st, func(tx pgx.Tx) {
		got, err := RunOwnerClaim(ctx, NewStore(), tx, ownerIssue, ownerArchitect, "g")
		if err == nil || got != "" || !strings.Contains(err.Error(), "task g") {
			t.Fatalf("the owner of task g, which the plan does not hold = %q, %v; want no claim and an error naming g", got, err)
		}
	})
}
