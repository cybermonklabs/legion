package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/wait"
	"github.com/jackc/pgx/v5"
)

func (r *outbox) waitRetainedTaskNotice(ctx context.Context, row record.OutboxRow) error {
	imported, err := store.ReadOnly(ctx, r.pool, "read the import receipt of a retained notice", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		var imported bool
		err := tx.QueryRow(ctx, `select imported_at is not null from task_workflow_imports
			where issue = $1 and coalesce(legacy->'outbox', '[]'::jsonb) @> jsonb_build_array(jsonb_build_object('id', $2::bigint, 'kind', 'notice'))`,
			row.Issue, row.ID).Scan(&imported)
		return imported, err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err == nil && !imported {
		return wait.Errorf("retained notice %d waits for the task import of %s", row.ID, row.Issue)
	}
	return err
}

func (r *outbox) retainedTaskWaitDue(ctx context.Context, row record.OutboxRow, due record.WaitDue) (bool, error) {
	stage, err := store.ReadTaskWorkflowImport(ctx, r.pool, row.Issue)
	if err != nil || stage.ID == "" {
		return false, err
	}
	if stage.Imported {
		var converted dispatch.TaskWorkflowImport
		if err := json.Unmarshal(stage.Payload, &converted); err != nil {
			return true, err
		}
		if i := slices.IndexFunc(converted.Waits, func(w dispatch.TaskImportWait) bool { return w.ID == due.ID }); i >= 0 {
			return true, r.deliverRetainedTaskWait(ctx, row, converted, converted.Waits[i])
		}
	}
	var source store.LegacyTaskSource
	if err := json.Unmarshal(stage.Legacy, &source); err != nil {
		return true, err
	}
	for _, run := range source.Runs {
		if run.Wait == nil || run.Wait.ID != due.ID {
			continue
		}
		if run.Wait.EndedAt != nil {
			return true, nil
		}
		if !stage.Imported {
			return true, wait.Errorf("retained wait %s waits for the task import of %s", due.ID, row.Issue)
		}
		open, err := r.retainedTaskWaitOpen(ctx, row.Issue, due.ID, run.Wait.Session)
		if err == nil && open {
			err = fmt.Errorf("retained wait %s is missing from the imported workflow of %s", due.ID, row.Issue)
		}
		return true, err
	}
	return false, nil
}

func (r *outbox) retainedTaskWaitOpen(ctx context.Context, issue, id, session string) (bool, error) {
	return store.ReadOnly(ctx, r.pool, "read whether the original wait still stands", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		var standing bool
		err := tx.QueryRow(ctx, `select exists (select 1 from step_starts
			where issue = $1 and declared_wait->>'id' = $2 and declared_wait->>'session' = $3
			and not (declared_wait ? 'endedAt'))`, issue, id, session).Scan(&standing)
		return standing, err
	})
}

func (r *outbox) deliverRetainedTaskWait(ctx context.Context, row record.OutboxRow, converted dispatch.TaskWorkflowImport, held dispatch.TaskImportWait) error {
	standing, err := r.retainedTaskWaitOpen(ctx, row.Issue, held.ID, held.Session)
	if err != nil || !standing {
		return err
	}
	if held.WakeAt.After(r.now()) {
		return wait.Until(held.WakeAt, "the original task wait deadline has not arrived")
	}
	attempt := findImportAttempt(converted.Attempts, held.Attempt)
	if attempt == nil || converted.Plan == nil {
		return fmt.Errorf("retained wait %s has no imported attempt %s", held.ID, held.Attempt)
	}
	i := slices.IndexFunc(converted.Plan.Tasks, func(task dispatch.TaskImportPlanTask) bool { return task.ID == attempt.Task })
	if i < 0 || len(attempt.Launches) == 0 {
		return fmt.Errorf("retained wait %s has no imported launch for %s", held.ID, held.Attempt)
	}
	binding := attempt.Launches[len(attempt.Launches)-1]
	source := "its launch ended"
	if binding.Session == held.Session && !binding.Retired {
		client, ok := r.dispatch.(dispatch.TaskWorkflowClient)
		if !ok {
			return fmt.Errorf("cannot read task authority for retained wait %s", held.ID)
		}
		key := claim.TaskLaunch{Issue: row.Issue, Task: importedTaskKey(converted.Plan.Tasks[i].WorkflowTask), Attempt: held.Attempt, Launch: binding.Number}
		proof := claim.TaskLaunchProof{TeamRun: attempt.TeamRun, BindingID: binding.BindingID}
		eligible, err := client.TaskLaunchEligible(ctx, key, held.Session, proof)
		if err != nil {
			return err
		}
		if eligible {
			paused, err := store.ReadOnly(ctx, r.pool, "read the project pause for the retained wait", func(ctx context.Context, tx pgx.Tx) (bool, error) {
				var paused bool
				err := tx.QueryRow(ctx, `select exists (
					select 1 from project_pauses where project = $1 and ended_at is null)`, r.dispatchProject).Scan(&paused)
				return paused, err
			})
			if err != nil {
				return err
			}
			if paused {
				return wait.Errorf("retained wait %s waits for project %s to resume", held.ID, r.dispatchProject)
			}
			if r.reportSender == nil {
				return fmt.Errorf("cannot deliver retained wait %s without a session sender", held.ID)
			}
			text := fmt.Sprintf("The time of your wait %s came.\nYou waited on this: %s\nContinue the work as it stands. If you must wait more, declare a new wait.", held.ID, held.WaitingOn)
			if err := r.reportSender(ctx, notify.Message{Target: held.Session, SourceSession: dispatch.DaemonSession(r.dispatchProject),
				Text: text, IdempotencyKey: record.OutboxPublishKey(row.ID, row.CreatedAt), LiveOnly: true}); err != nil {
				return err
			}
			source = "its time came"
		}
	}
	return store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update step_starts set declared_wait = declared_wait ||
			jsonb_build_object('endedAt', $4::timestamptz, 'endCause', $5::text, 'endedBy', $6::text)
			where issue = $1 and declared_wait->>'id' = $2 and declared_wait->>'session' = $3 and not (declared_wait ? 'endedAt')`,
			row.Issue, held.ID, held.Session, r.now(), source, "wait-due:"+held.ID)
		return err
	})
}
