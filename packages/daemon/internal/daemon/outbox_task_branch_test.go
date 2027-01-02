package daemon

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	stepplan "github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

var taskBranchIssue = record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
	Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "A"}

type taskBranchRig struct {
	pool    *store.Pool
	records *record.Postgres
	github  *githubtest.GitRepo
	runner  *outbox
}

type plannedTask struct {
	id       string
	needs    []string
	stepType stepplan.Type
}

func plannedRows(version int, tasks []plannedTask) ([]record.PlanTask, []record.PlanStep) {
	issue := taskBranchIssue
	var rows []record.PlanTask
	var steps []record.PlanStep
	shape := make([]stepplan.Task, len(tasks))
	for i, task := range tasks {
		shape[i] = stepplan.Task{ID: task.id, Needs: task.needs}
	}
	if sinks := stepplan.Sinks(shape); len(sinks) > 1 {
		tasks = append(slices.Clone(tasks), plannedTask{id: "z", needs: sinks})
	}
	for _, task := range tasks {
		role, kind := "implementer", task.stepType
		switch kind {
		case "":
			kind = stepplan.TypeImplementation
		case stepplan.TypeReview:
			role = "reviewer"
		case stepplan.TypeTesting:
			role = "tester"
		}
		rows = append(rows, record.PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: task.id, PlanVersion: version, BlockText: "Task " + task.id + ".",
			Needs: task.needs, State: record.TaskWaiting})
		steps = append(steps, record.PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: task.id, Position: 1, Role: role, Type: kind})
	}
	return rows, steps
}

func newTaskBranchRig(t *testing.T, tasks ...plannedTask) *taskBranchRig {
	t.Helper()
	ctx := t.Context()
	rig := &taskBranchRig{pool: isolatedOutboxPool(t), records: record.NewStore(), github: githubtest.GitRepository(t, "acme", "widgets", "main")}
	api := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if !rig.github.Handler(w, r) {
			githubtest.Unexpected(t, w, r)
		}
	}})
	rig.runner = &outbox{log: quietLogger(), pool: rig.pool, dispatchProject: "LEGION", records: rig.records, tokens: roleTokens{}, project: "legion", githubAPI: api, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	engine := workflow.New(rig.records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	rig.runner.handlers = []intake.Handler{engine}
	issue := taskBranchIssue
	v := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner, GivenAt: time.Now()}
	rows, steps := plannedRows(1, tasks)
	steps = record.NameAgents(nil, nil, nil, steps)
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := rig.records.PutPlan(ctx, tx, v, rows, steps); err != nil {
			return err
		}
		for _, task := range tasks {
			id := storedTaskID(t, tx, rig.records, issue.Key, issue.Generation, task.id)
			if _, err := rig.records.AssignTaskBranch(ctx, tx, id); err != nil {
				return err
			}
			if err := rig.records.MoveTask(ctx, tx, id, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
				return err
			}
		}
		return engine.WriteIssue(ctx, tx, issue)
	}); err != nil {
		t.Fatalf("store the plan of %s: %v", issue.Key, err)
	}
	return rig
}

func (rig *taskBranchRig) task(t *testing.T, id string) record.PlanTask {
	t.Helper()
	issue := taskBranchIssue
	var stored *record.StoredPlan
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		stored, err = rig.records.Plan(ctx, tx, issue.Key, issue.Generation)
		return err
	}); err != nil {
		t.Fatalf("read the plan of %s: %v", issue.Key, err)
	}
	task, ok := stored.TaskOf(id)
	if !ok {
		t.Fatalf("the plan of %s holds no task %s", issue.Key, id)
	}
	return task
}

func (rig *taskBranchRig) branch(t *testing.T, id string) string {
	t.Helper()
	return rig.task(t, id).BranchOf(taskBranchIssue.Key)
}

func (rig *taskBranchRig) execute(id int64) error {
	ctx := context.Background()
	now := time.Now()
	var row record.OutboxRow
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		claimed, ok, err := rig.records.ClaimRow(ctx, tx, id, now, time.Minute)
		if err == nil && !ok {
			err = fmt.Errorf("outbox row %d could not be claimed", id)
		}
		row = claimed
		return err
	}); err != nil {
		return err
	}
	ran := rig.runner.execute(ctx, row)
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if ran == nil {
			return rig.records.FinishOutbox(ctx, tx, row.ID, row.LeaseToken)
		}
		return rig.records.RetryOutbox(ctx, tx, row.ID, row.LeaseToken, now, ran.Error(), nil)
	}); err != nil {
		return err
	}
	return ran
}

func (rig *taskBranchRig) serve(t *testing.T, intercept func(w http.ResponseWriter, r *http.Request) bool) {
	t.Helper()
	rig.runner.githubAPI = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if !intercept(w, r) && !rig.github.Handler(w, r) {
			githubtest.Unexpected(t, w, r)
		}
	}})
}
