// This file holds the readers of the task an issue's verifying stands over. It is an external test
// package because it reads the state the daemon itself serves: internal/projection builds that
// state and imports this package, so a file inside package api could not call it. It reads the
// completion refusal's words through AttestationWaitingMessage (export_test.go).
package api_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/projection"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// The tree root and the child of this file's fixture, the document of the child's plan, and the
// instant the fixture's version is given and its state projected at. The records name the project
// and the repository of waiting_reported_test.go (waitProject, waitRepo), which waitRepositories
// resolves.
const (
	verifyingRoot  = "LEGION-230"
	verifyingChild = "LEGION-231"
	verifyingDoc   = "artifact-plan-231"
)

var verifyingNow = time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)

// verifyingTask is one task of the child's plan: its id, its one step's role, what it needs, and
// where version 1 leaves it.
type verifyingTask struct {
	id, role string
	needs    []string
	state    record.TaskState
	place    record.TaskPlace
}

// A task held for the verifying names the task that verifying stands over, also once a version
// makes a task it adds the plan's sink. The child of a tree that is not live (its root done, no
// lifecycle) verifies over m, the task whose work merged, done at its merge (the record names m,
// plan_tasks.verifying_over); t, a tester of a, passed and waits for that verifying. The owner's
// version 2 adds x, which needs m, so x is the plan's sink: the workflow takes it, and since the
// tree is not live it keeps the version's request and starts nothing (workflow's versionChange), x
// waiting at no act and the child verifying at generation 1. The state then serves t waiting for
// the verifying of m (waitsFor.task), and a completion of t is refused with words that name m's
// verifying (attestationWaitingMessage, the words ATTESTATION_WAITING answers).
//
// The fault it catches is a reader that names the plan's sink, record.StoredPlan.MergingTasks:
// both name x, a task that waits at no act, where the core reads m as verifying.
func TestATaskHeldForTheVerifyingNamesTheTaskItStandsOverAfterAVersionMovesTheSink(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := testpg.CloneStore(t, "legion_api_test")
	records := record.NewStore()
	steps := config.DesignGateRootIssues.Steps()
	architect, err := claim.NewToken("legion", verifyingRoot, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	step := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	v1 := []verifyingTask{
		{id: "a", role: "implementer", state: record.TaskDone, place: step},
		{id: "m", role: "implementer", needs: []string{"t"}, state: record.TaskDone, place: record.TaskPlace{Kind: record.PlaceMerge}},
		{id: "t", role: "tester", needs: []string{"a"}, state: record.TaskPassed, place: step},
	}
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		root := record.Issue{Key: verifyingRoot, Tree: verifyingRoot, Project: waitProject, Title: verifyingRoot, Generation: 1,
			Status: "done", DispatchStatus: "done", Rank: "U", Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, HandedOver: true}
		if _, err := recordtest.SeedAt(ctx, tx, records, root, phase.Done); err != nil {
			return err
		}
		parent := verifyingRoot
		child := record.Issue{Key: verifyingChild, Tree: verifyingRoot, Parent: &parent, Project: waitProject, Title: verifyingChild, Generation: 1,
			Status: "in_progress", DispatchStatus: "in_progress", Rank: "V", Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo,
			HandedOver: true, OwnState: record.IssueVerifying}
		if err := records.PutStanding(ctx, tx, child, record.PhaseCopy{Phase: phase.Verifying}); err != nil {
			return err
		}
		version := record.PlanVersion{Issue: verifyingChild, Generation: 1, Version: 1, ArtifactID: verifyingDoc, Source: record.PlanSourceOwner,
			GivenBy: architect, GivenAt: verifyingNow.Add(-2 * time.Hour)}
		var tasks []record.PlanTask
		var planSteps []record.PlanStep
		for _, task := range v1 {
			tasks = append(tasks, record.PlanTask{Issue: verifyingChild, Generation: 1, Task: task.id, PlanVersion: 1, BlockText: "Do " + task.id + ".",
				Needs: task.needs, State: task.state, Place: task.place})
			planSteps = append(planSteps, record.PlanStep{Issue: verifyingChild, Generation: 1, Task: task.id, Position: 1, Role: task.role,
				Type: plan.BuiltinRoles()[task.role].Type, Agent: claim.Agent(task.role + "-" + task.id)})
		}
		if err := records.PutPlan(ctx, tx, version, tasks, planSteps); err != nil {
			return err
		}
		held := verifyingNow.Add(-time.Hour)
		if err := records.SetStepWait(ctx, tx, verifyingChild, 1, "t", record.StepWaitVerifying, &held); err != nil {
			return err
		}
		return records.MarkVerifyingOver(ctx, tx, verifyingChild, 1, "m")
	}); err != nil {
		t.Fatalf("seed the child verifying over m: %v", err)
	}

	engine := workflow.New(records, workflow.Config{Project: waitProject, Repositories: waitRepositories{}, Steps: steps,
		Clock: func() time.Time { return verifyingNow }}, slog.New(slog.NewTextHandler(io.Discard, nil)), workflowtest.Core)
	given := plan.Plan{ArtifactID: verifyingDoc, Version: 2}
	for _, task := range append(v1, verifyingTask{id: "x", role: "implementer", needs: []string{"m"}}) {
		given.Tasks = append(given.Tasks, plan.Task{ID: task.id, Needs: task.needs, Text: "Do " + task.id + ".", Steps: []plan.Step{{Role: task.role}}})
	}
	fact := intake.PlanGiven{Issue: verifyingChild, Generation: 1, GivenBy: architect, Plan: given,
		Held: intake.HeldPlan{ArtifactID: verifyingDoc, Version: 1}}
	result, err := intake.ApplyFact(ctx, st.Pool(), "api", "plan:"+verifyingChild+":1:"+verifyingDoc+":2", fact, engine)
	if err != nil || result.Refusal != nil {
		t.Fatalf("version 2, which adds x needing m = %+v, %v; want it taken", result.Refusal, err)
	}

	var (
		child  *record.Issue
		stored *record.StoredPlan
		state  api.State
	)
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if child, err = records.Issue(ctx, tx, verifyingChild); err != nil {
			return err
		}
		if stored, err = records.Plan(ctx, tx, verifyingChild, 1); err != nil {
			return err
		}
		state, err = projection.Project(ctx, projection.Inputs{Tx: tx, Store: records, Project: waitProject, Steps: steps, Now: verifyingNow})
		return err
	}); err != nil {
		t.Fatalf("read the child after version 2: %v", err)
	}
	m, _ := stored.TaskOf("m")
	x, _ := stored.TaskOf("x")
	held, _ := stored.TaskOf("t")
	sinks := stored.MergingTasks()
	if child == nil || child.OwnState != record.IssueVerifying || child.Generation != 1 || stored.Version.Version != 2 || !slices.Equal(sinks, []string{"x"}) ||
		x.State != record.TaskWaiting || x.Place.Started() || m.State != record.TaskDone || !m.VerifyingOver ||
		held.State != record.TaskPassed || held.StepWait != record.StepWaitVerifying {
		t.Fatalf("setup: after version 2 the child = %+v at plan version %d with sinks %q; x %s at %+v, m %s named %t, t %s waiting for %q; "+
			"want it verifying at generation 1 with the request kept, version 2 in force with sink x waiting at no act, m done and named, t passed and waiting for the verifying",
			child, stored.Version.Version, sinks, x.State, x.Place, m.State, m.VerifyingOver, held.State, held.StepWait)
	}

	var served *api.TaskView
	for i, view := range state.Issues[verifyingChild].Tasks {
		if view.ID == "t" {
			served = &state.Issues[verifyingChild].Tasks[i]
		}
	}
	switch {
	case served == nil:
		t.Errorf("%s serves no task t: %+v", verifyingChild, state.Issues[verifyingChild].Tasks)
	case served.Wait != string(record.StepWaitVerifying) || served.WaitsFor == nil || *served.WaitsFor != (api.AgentStepView{Task: "m"}):
		shown, _ := json.Marshal(served)
		t.Errorf("t serves %s; want it waiting for the verifying of m, the task the verifying stands over, not x, the plan's sink", shown)
	}
	if refusal := api.AttestationWaitingMessage(stored, held); !strings.Contains(refusal, "waits for the verifying of task m,") {
		t.Errorf("the completion refusal of t = %q; want it to name the verifying of m, the task the verifying stands over, not x, the plan's sink", refusal)
	}
}
