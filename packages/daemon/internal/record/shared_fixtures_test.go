package record

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// These fixtures serve both record and record_test. The external tests use the bodies exported
// by export_test.go, so the packages share setup without an import cycle.

// The plan fixture: the owner, a second owner, the issue and the plan document of the plan tests,
// the role of its first step and the moment it is given at.
const (
	planOwner   claim.Token = "legion-legion-legion-208-architect"
	otherOwner  claim.Token = "legion-legion-legion-300-architect"
	planIssue               = "LEGION-208"
	planAuthor              = "artifact-plan-208"
	planStepOne             = "implementer"
)

var planGivenAt = time.Date(2026, 11, 17, 3, 0, 0, 0, time.UTC)

// atFirstStep is where a task's start moves it: its first step.
var atFirstStep = TaskPlace{Kind: PlaceStep, Position: 1}

// implementerSteps is one step of each of tasks of the plan of issue at generation, its
// implementer's, the first place each runs at.
func implementerSteps(issue string, generation uint64, tasks ...string) []PlanStep {
	steps := make([]PlanStep, len(tasks))
	for i, task := range tasks {
		steps[i] = PlanStep{Issue: issue, Generation: generation, Task: task, Position: 1, Role: planStepOne, Type: "implementation"}
	}
	return steps
}

// planRole fills every stored role field so round trips expose a dropped column.
func planRole(issue string, generation uint64, version int, name string) PlanRole {
	return PlanRole{
		Issue: issue, Generation: generation, Role: name, PlanVersion: version,
		Type: "testing", Model: "listed-model", Prompt: "# " + name + "\n\nProbe the change.\n",
	}
}

// ownersPlan is a plan of one task, a, with two steps, the implementer and the reviewer, as an
// owner gives it at version: every field of each of its rows is written, so a round trip that
// drops a column is a round trip the plan tests can fail for.
func ownersPlan(issue string, generation uint64, version int, givenBy claim.Token, at time.Time) (PlanVersion, []PlanTask, []PlanStep) {
	v := PlanVersion{Issue: issue, Generation: generation, Version: version, ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: givenBy, GivenAt: at}
	tasks := []PlanTask{{
		Issue: issue, Generation: generation, Task: "a", PlanVersion: version, BlockText: "Build the widget.",
		Needs: []string{"b"}, Merges: true,
		StepsByDefault: true, State: TaskWaiting,
	}}
	steps := []PlanStep{
		{Issue: issue, Generation: generation, Task: "a", Position: 1, Role: planStepOne, Type: "implementation", AgentKey: "fast"},
		{Issue: issue, Generation: generation, Task: "a", Position: 2, Role: "reviewer", Type: "review"},
	}
	return v, tasks, steps
}

func putPlan(t *testing.T, tx pgx.Tx, v PlanVersion, tasks []PlanTask, steps []PlanStep) {
	t.Helper()
	if err := NewStore().PutPlan(context.Background(), tx, v, tasks, steps); err != nil {
		t.Fatalf("put version %d of the plan of %s at generation %d: %v", v.Version, v.Issue, v.Generation, err)
	}
	stored := readPlan(t, tx, v.Issue, v.Generation)
	for i := range tasks {
		row, ok := stored.TaskOf(tasks[i].Task)
		if !ok {
			t.Fatalf("the written plan holds no task %s", tasks[i].Task)
		}
		tasks[i].ID = row.ID
	}
}

// putPlanThenMoveTasks writes v as a version gives it (putPlan), each of tasks given waiting at no
// act with its text alone, and then takes each task, in tasks' order, where tasks has it, through the
// writes the walk takes a task there with: the move of its start (MoveTask, to running for a held
// task and a task stopped at a place, whose hold or stop is written last) and the branch that start
// gives it (AssignTaskBranch), its counts of returns (PutReturnCounts), and its hold (HoldTask) or
// its stop (StopTask). A task that already stands where tasks has it, as a task an earlier version
// gave can, is not moved. It fails t where those writes leave a task otherwise than tasks has it,
// so no test seeds a task where the daemon's own writes cannot put it. Each of tasks takes its
// stored identity, as putPlan gives it.
func putPlanThenMoveTasks(t *testing.T, tx pgx.Tx, v PlanVersion, tasks []PlanTask, steps []PlanStep) {
	t.Helper()
	given := make([]PlanTask, len(tasks))
	for i, task := range tasks {
		given[i] = PlanTask{Issue: task.Issue, Generation: task.Generation, Task: task.Task, PlanVersion: task.PlanVersion,
			BlockText: task.BlockText, Needs: task.Needs, Merges: task.Merges, StepsByDefault: task.StepsByDefault, State: TaskWaiting}
	}
	putPlan(t, tx, v, given, steps)
	for i := range tasks {
		tasks[i].ID = given[i].ID
		moveTaskTo(t, tx, tasks[i])
	}
}

// moveTaskTo takes the stored task want names where want has it (putPlanThenMoveTasks).
func moveTaskTo(t *testing.T, tx pgx.Tx, want PlanTask) {
	t.Helper()
	ctx, records := context.Background(), NewStore()
	stands := func() PlanTask {
		t.Helper()
		got, ok := readPlan(t, tx, want.Issue, want.Generation).TaskOf(want.Task)
		if !ok {
			t.Fatalf("the plan of %s at generation %d holds no task %s", want.Issue, want.Generation, want.Task)
		}
		return got
	}
	if sameStanding(stands(), want) {
		return
	}
	moved := want.State
	switch {
	case want.State == TaskHeld, want.State == TaskStopped && want.Place.Started():
		moved = TaskRunning
	case want.State == TaskStopped:
		moved = TaskWaiting
	}
	must(t, records.MoveTask(ctx, tx, want.ID, want.Place, moved))
	if want.Branch != "" {
		_, err := records.AssignTaskBranch(ctx, tx, want.ID)
		must(t, err)
	}
	if c := want.Counts; c.Pass != 0 || c.Rounds != 0 || c.ConflictRounds != 0 || len(c.BackwardMoves) != 0 || c.CapTold != 0 {
		must(t, records.PutReturnCounts(ctx, tx, want.Issue, want.Generation, want.Task, c))
	}
	switch want.State {
	case TaskHeld:
		must(t, records.HoldTask(ctx, tx, want.ID, want.HoldReason))
	case TaskStopped:
		must(t, records.StopTask(ctx, tx, want.ID, want.StoppedReason))
	}
	if got := stands(); !sameStanding(got, want) {
		t.Fatalf("task %s of %s at generation %d stands as %+v after its moves, want %+v: no write of the daemon puts it there",
			want.Task, want.Issue, want.Generation, got, want)
	}
}

// sameStanding says whether got stands where want has it: every field of where a task stands and
// of what its walk keeps, an empty list or map read as none, as the store reads it back.
func sameStanding(got, want PlanTask) bool {
	standing := func(task PlanTask) (PlanTask, *time.Time) {
		since := task.StepWaitSince
		task.ID, task.Issue, task.Generation, task.Task, task.PlanVersion = TaskID{}, "", 0, "", 0
		task.BlockText, task.Needs, task.Merges, task.StepsByDefault, task.StepWaitSince = "", nil, false, false, nil
		if len(task.Counts.BackwardMoves) == 0 {
			task.Counts.BackwardMoves = nil
		}
		if len(task.JoinConflicts) == 0 {
			task.JoinConflicts = nil
		}
		if len(task.JoinedInputs) == 0 {
			task.JoinedInputs = nil
		}
		if len(task.JoinReported) == 0 {
			task.JoinReported = nil
		}
		return task, since
	}
	g, gotSince := standing(got)
	w, wantSince := standing(want)
	if (gotSince == nil) != (wantSince == nil) || gotSince != nil && !gotSince.Equal(*wantSince) {
		return false
	}
	return reflect.DeepEqual(g, w)
}

func readPlan(t *testing.T, tx pgx.Tx, issue string, generation uint64) *StoredPlan {
	t.Helper()
	plan, err := NewStore().Plan(context.Background(), tx, issue, generation)
	if err != nil {
		t.Fatalf("read the plan of %s at generation %d: %v", issue, generation, err)
	}
	return plan
}

// chainIssue is one member of the tree the chain tests are read over, on the repository every
// record carries.
func chainIssue(key, tree, parent string, stands phase.Phase, status string) Issue {
	issue := Issue{Key: key, Tree: tree, Project: "LEGION", Title: key, Phase: stands, Generation: 1,
		Status: status, DispatchStatus: status, Rank: key, HandedOver: true,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	if parent != "" {
		issue.Parent = ParentOf(parent)
	}
	return issue
}

// recordOf is the record of key among members.
func recordOf(members []Issue, key string) Issue {
	for _, member := range members {
		if member.Key == key {
			return member
		}
	}
	return Issue{}
}

// inLine says whether key stands in the waiting line.
func inLine(line []LineEntry, key string) bool {
	for _, entry := range line {
		if entry.Issue.Key == key {
			return true
		}
	}
	return false
}

// withPriority is issue with its own Dispatch priority set to priority.
func withPriority(issue Issue, priority Priority) Issue {
	issue.Priority = priority
	return issue
}

func keysOf(issues []Issue) []string {
	keys := make([]string, len(issues))
	for i, issue := range issues {
		keys[i] = issue.Key
	}
	return keys
}
