package workflowcore_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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
		_, err := tx.Exec(ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
			values ($1, 'LEGION', gen_random_uuid(), 7,
				'[{"id":"default","legacy_task":"default","legacy_place":1,"generation":7,"role":"planner","type":"planning"}]', '{}')`, issueKey)
		return err
	})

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
	const currentRun = `select count(*) from step_starts where issue = $1 and role = 'planner' and generation = 7 and run = 'open'`
	if n := r.count(currentRun, issueKey); n != 1 {
		t.Fatalf("before settlement the current generation has %d open planner runs, want 1", n)
	}
	settle("settle-serving-workflow")
	if n := r.count(currentRun, issueKey); n != 1 {
		t.Fatalf("after settlement the current generation has %d open planner runs, want 1", n)
	}

	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update step_starts set generation = 6
			where issue = $1 and role = 'planner' and run = 'open'`, issueKey)
		return err
	})
	const oldRun = `select count(*) from step_starts where issue = $1 and role = 'planner' and generation = 6`
	if n := r.count(oldRun+` and run = 'open'`, issueKey); n != 1 {
		t.Fatalf("before settlement the previous generation has %d open planner runs, want 1", n)
	}
	settle("settle-imported-workflow")
	if n := r.count(oldRun+` and run = 'ended'`, issueKey); n != 1 {
		t.Fatalf("after settlement for the staged task workflow, the previous generation has %d ended planner runs, want 1", n)
	}
}

func TestTaskWorkflowImportKeepsEarlierRunsWithCustody(t *testing.T) {
	t.Parallel()
	for _, custody := range []string{"serving", "queued"} {
		t.Run(custody, func(t *testing.T) {
			t.Parallel()
			r, _ := planned(t)
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `update step_starts set generation = 6
					where issue = $1 and role = 'planner' and run = 'open'`, issueKey); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
					select $1, 'LEGION', gen_random_uuid(), 7,
						'[{"id":"plan","block_id":"plan-block","legacy_task":"default","legacy_place":1,"generation":7,"role":"planner","type":"planning"}]',
						jsonb_build_object(
							'tasks', '[{"task":"default","block_id":"plan-block","generation":6,"state":"running"}]'::jsonb,
							'runs', jsonb_build_array(to_jsonb(r)),
							'claims', case when $2 = 'serving' then jsonb_build_array(jsonb_build_object(
								'token', r.claim, 'role', r.role, 'session', 'serving-planner', 'generation', 1,
								'serving_generation', r.generation, 'served_entry', r.entry)) else '[]'::jsonb end,
							'deliveries', case when $2 = 'queued' then jsonb_build_array(jsonb_build_object(
								'claim_token', r.claim, 'role', r.role, 'delivery_id', 'queued-plan', 'plan_task', r.task,
								'generation', r.generation, 'entry', r.entry, 'queued_at', $3::timestamptz)) else '[]'::jsonb end)
					from retained_runs r where issue = $1 and generation = 6 and run = 'open'`, issueKey, custody, epoch)
				return err
			})
			stage, err := store.ReadTaskWorkflowImport(t.Context(), r.facts, issueKey)
			if err != nil {
				t.Fatal(err)
			}
			var source store.LegacyTaskSource
			if err := json.Unmarshal(stage.Legacy, &source); err != nil || len(source.Runs) != 1 {
				t.Fatalf("staged runs = %+v, want the one earlier planner: %v", source.Runs, err)
			}
			run := source.Runs[0]
			task, stopped, err := source.SelectedTaskForRun(issueKey, stage.Tasks, stage.Generation, run)
			if err != nil || task != "plan" || stopped {
				t.Fatalf("selected task = %q, stopped = %t, want the live task plan: %v", task, stopped, err)
			}
			live, err := source.LiveTaskLaunches(issueKey, stage.Generation, nil)
			if err != nil {
				t.Fatal(err)
			}
			queued, err := source.QueuedTaskRuns(issueKey)
			if err != nil {
				t.Fatal(err)
			}
			if live[run.ID(issueKey)].Session == "" && queued[run.ID(issueKey)].ID == "" {
				t.Fatalf("the import holds no %s custody of the earlier planner", custody)
			}

			c := r.adapter()
			events := workflowcore.NewEvents(r.runner(), c)
			settle := func(key string) {
				t.Helper()
				r.scoped("settle an imported issue with retained custody", func(ctx context.Context, tx pgx.Tx) error {
					return events.Settle(c.OpenFact(ctx), tx, issueKey, key)
				})
				if n := r.count(`select count(*) from step_starts where issue = $1 and role = 'planner' and generation = 6 and run = 'open'`, issueKey); n != 1 {
					t.Fatalf("%s left %d earlier planner runs open, want one with %s custody", key, n, custody)
				}
			}
			settle("settle-staged-import")
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `update task_workflow_imports set payload =
					jsonb_build_object('attempts', jsonb_build_array(jsonb_build_object('id', $2::text, 'current', true)))
					where issue = $1`, issueKey, run.ID(issueKey))
				return err
			})
			settle("settle-sealed-import")
		})
	}
}
