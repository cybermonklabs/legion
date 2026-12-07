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

// issueArchitect is the architect of LEGION-210 itself, the owner OwnerClaim names for each task of
// its top level by rule, and the architect that gave the plan RunOwnerClaim's test reads.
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
// start record of the acceptance names it, in the architect's role. A task the plan does not hold
// is an error, naming it, with no role. The owner of a part is TestThePartsOwnerIsItsTasksSubOwner's.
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
			if got, role, err := OwnerClaim(ownerIssue, tc.run, tc.task); err != nil || got != issueArchitect || role != claim.RoleArchitect {
				t.Fatalf("the owner of task %q = %q (role %q), %v; want the architect of its issue, %s, in the architect's role", tc.task, got, role, err, issueArchitect)
			}
		})
	}

	got, role, err := OwnerClaim(ownerIssue, withParts, "g")
	if err == nil || got != "" || role != "" || !strings.Contains(err.Error(), "task g") {
		t.Fatalf("the owner of task g, which the plan does not hold = %q (role %q), %v; want no claim, no role and an error naming g", got, role, err)
	}
}

// The owner of a part of task P is the sub-owner of P (OwnerClaim): the claim of the agent of P's
// sub-owner (plan.SubOwnerAgent) on the run's issue, LEGION-210, in that issue's project, in the
// sub-owner's role. Each part of P has that one owner. A part of a part is owned by the sub-owner
// of the part it stands under, and the agent of a task of a long id is named for its hash. An issue
// whose project spells no claim token gives no claim and no role, and the answer is then an error
// naming the part and its task.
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
			if got, role, err := OwnerClaim(ownerIssue, run, tc.task); err != nil || got != tc.want || role != claim.RoleSubOwner {
				t.Fatalf("the owner of the part %s = %q (role %q), %v; want its task's sub-owner, %s, in the sub-owner's role", tc.task, got, role, err, tc.want)
			}
		})
	}

	noProject := ownerIssue
	noProject.Project = "--"
	got, role, err := OwnerClaim(noProject, run, "f1")
	if err == nil || got != "" || role != "" || !strings.Contains(err.Error(), "part f1 of task f ") {
		t.Fatalf("the owner of the part f1 of an issue whose project spells no claim = %q (role %q), %v; want no claim, no role and an error naming f1 and f", got, role, err)
	}
}

// RunOwnerClaim is OwnerClaim of the task its reader names, over the plan the store holds for the
// issue at its generation: on a stored plan of several tasks, one of them a part, the issue's own
// architect for each task of the top level, the sub-owner of its task for the part, in the
// sub-owner's role, and the architect for "", a reader that acts for no one task, whose plan is not
// read. A generation with no plan rows answers the architect for its default task, and a task the
// plan does not hold is an error naming it.
//
// The fault is a reader of the owner's claim that infers the run's one task, which a plan of
// several tasks does not have. The control is RunOwnerClaim reading the plan's one task
// (StoredPlan.Task): every row on the plan fails with that read's error.
func TestTheRunsOwnerIsTheOwnerOfTheTaskItsReaderNames(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	run := runOfTasks(PlanTask{Task: "f", OwnerRole: "architect"}, PlanTask{Task: "f1", PartOf: "f"}, PlanTask{Task: "h", Needs: []string{"f"}})
	run.Version.GivenBy, run.Version.GivenAt = issueArchitect, planGivenAt
	for i := range run.Tasks {
		run.Tasks[i].PlanVersion, run.Tasks[i].State = run.Version.Version, TaskWaiting
	}
	inTx(t, st, func(tx pgx.Tx) { putPlan(t, tx, run.Version, run.Tasks, nil) })

	for _, tc := range []struct {
		name       string
		generation uint64
		task       string
		want       claim.Token
		role       claim.Role
	}{
		{name: "a task of the top level", generation: 1, task: "f", want: issueArchitect, role: claim.RoleArchitect},
		{name: "another task of the top level", generation: 1, task: "h", want: issueArchitect, role: claim.RoleArchitect},
		{name: "a part", generation: 1, task: "f1", want: "legion-legion-legion-210-sub-owner-f", role: claim.RoleSubOwner},
		{name: "no one task", generation: 1, task: "", want: issueArchitect, role: claim.RoleArchitect},
		{name: "a run with no plan rows", generation: 2, task: "default", want: issueArchitect, role: claim.RoleArchitect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issue := ownerIssue
			issue.Generation = tc.generation
			inTx(t, st, func(tx pgx.Tx) {
				got, role, err := RunOwnerClaim(ctx, NewStore(), tx, issue, tc.task)
				if err != nil || got != tc.want || role != tc.role {
					t.Fatalf("the owner of task %q of LEGION-210 at generation %d = %q (role %q), %v; want %s (role %q)",
						tc.task, tc.generation, got, role, err, tc.want, tc.role)
				}
			})
		})
	}

	inTx(t, st, func(tx pgx.Tx) {
		got, role, err := RunOwnerClaim(ctx, NewStore(), tx, ownerIssue, "g")
		if err == nil || got != "" || role != "" || !strings.Contains(err.Error(), "task g") {
			t.Fatalf("the owner of task g, which the plan does not hold = %q (role %q), %v; want no claim, no role and an error naming g", got, role, err)
		}
	})
}
