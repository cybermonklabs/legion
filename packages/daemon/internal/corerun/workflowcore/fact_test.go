package workflowcore_test

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	engine "github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestAnApplyInsideAHandlersFactLeavesItsSettleToTheHandler(t *testing.T) {
	t.Parallel()
	r, _ := planned(t)
	handler := engine.New(record.NewStore(), engine.Config{Project: "LEGION", Clock: func() time.Time { return epoch }}, slog.New(slog.DiscardHandler), workflowtest.Core)
	openPlanner := func(ctx context.Context, tx pgx.Tx) int {
		var n int
		if err := tx.QueryRow(ctx, `select count(*) from step_starts where issue = $1 and role = 'planner' and run = 'open'`, issueKey).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	var inside, settled int
	if err := store.TransactScoped(t.Context(), r.facts, "a handler's fact", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		fact := handler.OpenFact(ctx)
		if _, err := r.scripted(func(s *workflow.State) {
			s.Tasks[0].State = workflow.TaskDone
		}).Apply(fact, issueKey, "inside", workflowcore.Event(issueKey, workflow.Event{})); err != nil {
			return err
		}
		inside = openPlanner(fact, tx)
		if err := handler.SettleFact(fact, tx); err != nil {
			return err
		}
		settled = openPlanner(fact, tx)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if inside != 1 || settled != 0 {
		t.Fatalf("the planner's open runs = %d after the apply and %d after the handler's settle, want 1 and 0", inside, settled)
	}
}

func TestTaskWorkflowImportKeepsPositionalRunCleanup(t *testing.T) {
	t.Parallel()
	r, _ := planned(t)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update step_starts set generation = 6
			where issue = $1 and role = 'planner' and run = 'open'`, issueKey); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
			values ($1, 'LEGION', gen_random_uuid(), 7,
				'[{"id":"default","legacy_task":"default","legacy_place":1,"generation":7,"role":"planner","type":"planning"}]', '{}')`, issueKey)
		return err
	})

	const oldRun = `select count(*) from step_starts where issue = $1 and role = 'planner' and generation = 6`
	if n := r.count(oldRun+` and run = 'open'`, issueKey); n != 1 {
		t.Fatalf("before settlement the previous generation has %d open planner runs, want 1", n)
	}
	c := r.adapter()
	events := workflowcore.NewEvents(r.runner(), c)
	settle := func(key string) {
		t.Helper()
		if err := store.TransactScoped(t.Context(), r.facts, "settle the imported issue", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			return events.Settle(c.OpenFact(ctx), tx, issueKey, key)
		}); err != nil {
			t.Fatal(err)
		}
	}
	settle("settle-imported-workflow")
	if n := r.count(oldRun+` and run = 'ended'`, issueKey); n != 1 {
		t.Fatalf("after settlement for the staged task workflow, the previous generation has %d ended planner runs, want 1", n)
	}

	r.seedEntry(claim.RolePlanner, record.RunEntry{Entry: 2, Task: "plan the work", Given: "plan the work"})
	const currentRun = `select count(*) from step_starts where issue = $1 and role = 'planner' and generation = 7 and run = 'open'`
	if n := r.count(currentRun, issueKey); n != 1 {
		t.Fatalf("before settlement the current generation has %d open planner runs, want 1", n)
	}
	settle("settle-serving-workflow")
	if n := r.count(currentRun, issueKey); n != 1 {
		t.Fatalf("after settlement the current generation has %d open planner runs, want 1", n)
	}
}
