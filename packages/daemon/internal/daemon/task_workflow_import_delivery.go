package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	outboxkit "github.com/sjawhar/legion/daemon/internal/outbox"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/wait"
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

type retainedWaitDelivery struct {
	workflow dispatch.TaskWorkflowImport
	wait     dispatch.TaskImportWait
}

func (r *outbox) readRetainedWaitDue(ctx context.Context, row record.OutboxRow, due record.WaitDue) (*retainedWaitDelivery, outboxkit.Verdict, error) {
	stage, err := store.ReadTaskWorkflowImport(ctx, r.pool, row.Issue)
	if err != nil || stage.ID == "" {
		return nil, outboxkit.Verdict{}, err
	}
	if stage.Imported {
		var converted dispatch.TaskWorkflowImport
		if err := json.Unmarshal(stage.Payload, &converted); err != nil {
			return nil, outboxkit.Verdict{}, err
		}
		if i := slices.IndexFunc(converted.Waits, func(w dispatch.TaskImportWait) bool { return w.ID == due.ID }); i >= 0 {
			held := converted.Waits[i]
			standing, err := r.retainedTaskWaitOpen(ctx, row.Issue, held.ID, held.Session)
			if err != nil {
				return nil, outboxkit.Verdict{}, err
			}
			if !standing {
				return nil, outboxkit.Verdict{Drop: "the original task wait no longer stands"}, nil
			}
			if held.WakeAt.After(r.now()) {
				return nil, outboxkit.Verdict{}, wait.Until(held.WakeAt, "the original task wait deadline has not arrived")
			}
			return &retainedWaitDelivery{workflow: converted, wait: held}, outboxkit.Verdict{}, nil
		}
	}
	var source store.LegacyTaskSource
	if err := json.Unmarshal(stage.Legacy, &source); err != nil {
		return nil, outboxkit.Verdict{}, err
	}
	for _, run := range source.Runs {
		if run.Wait == nil || run.Wait.ID != due.ID {
			continue
		}
		if run.Wait.EndedAt != nil {
			return nil, outboxkit.Verdict{Drop: "the original task wait ended"}, nil
		}
		if !stage.Imported {
			return nil, outboxkit.Verdict{}, wait.Errorf("retained wait %s waits for the task import of %s", due.ID, row.Issue)
		}
		open, err := r.retainedTaskWaitOpen(ctx, row.Issue, due.ID, run.Wait.Session)
		if err != nil {
			return nil, outboxkit.Verdict{}, err
		}
		if open {
			return nil, outboxkit.Verdict{}, fmt.Errorf("retained wait %s is missing from the imported workflow of %s", due.ID, row.Issue)
		}
		return nil, outboxkit.Verdict{Drop: "the original task wait no longer stands"}, nil
	}
	return nil, outboxkit.Verdict{}, nil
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

func (r *outbox) deliverRetainedTaskWait(ctx context.Context, row record.OutboxRow, read *retainedWaitDelivery) error {
	converted, held := read.workflow, read.wait
	attempt := findImportAttempt(converted.Attempts, held.Attempt)
	if attempt == nil || converted.Plan == nil {
		return fmt.Errorf("retained wait %s has no imported attempt %s", held.ID, held.Attempt)
	}
	text := fmt.Sprintf("The time of your wait %s came.\nYou waited on this: %s\nContinue the work as it stands. If you must wait more, declare a new wait.", held.ID, held.WaitingOn)
	told, err := r.tellRetainedWorker(ctx, row, *converted.Plan, *attempt, held.ID, held.Session, text)
	if err != nil {
		return err
	}
	source := "its launch ended"
	if told {
		source = "its time came"
	}
	return store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update step_starts set declared_wait = declared_wait ||
			jsonb_build_object('endedAt', $4::timestamptz, 'endCause', $5::text, 'endedBy', $6::text)
			where issue = $1 and declared_wait->>'id' = $2 and declared_wait->>'session' = $3 and not (declared_wait ? 'endedAt')`,
			row.Issue, held.ID, held.Session, r.now(), source, "wait-due:"+held.ID)
		return err
	})
}

func (r *outbox) tellRetainedWorker(ctx context.Context, row record.OutboxRow, plan dispatch.TaskImportPlan, attempt dispatch.TaskImportAttempt,
	waitID, session, text string,
) (bool, error) {
	i := slices.IndexFunc(plan.Tasks, func(task dispatch.TaskImportPlanTask) bool { return task.ID == attempt.Task })
	if i < 0 || len(attempt.Launches) == 0 {
		return false, fmt.Errorf("retained wait %s has no imported launch for %s", waitID, attempt.ID)
	}
	binding := attempt.Launches[len(attempt.Launches)-1]
	if binding.Session != session || binding.Retired {
		return false, nil
	}
	client, ok := r.dispatch.(dispatch.TaskWorkflowClient)
	if !ok {
		return false, fmt.Errorf("cannot read task authority for retained wait %s", waitID)
	}
	key := claim.TaskLaunch{Issue: row.Issue, Task: importedTaskKey(plan.Tasks[i].WorkflowTask), Attempt: attempt.ID, Launch: binding.Number}
	proof := claim.TaskLaunchProof{TeamRun: attempt.TeamRun, BindingID: binding.BindingID}
	eligible, err := client.TaskLaunchEligible(ctx, key, session, proof)
	if taskCustodyRefusal(err) || err == nil && !eligible {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	paused, err := store.ReadOnly(ctx, r.pool, "read the project pause for the retained wait", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		var paused bool
		err := tx.QueryRow(ctx, `select exists (
			select 1 from project_pauses where project = $1 and ended_at is null)`, r.dispatchProject).Scan(&paused)
		return paused, err
	})
	if err != nil {
		return false, err
	}
	if paused {
		return false, wait.Errorf("retained wait %s waits for project %s to resume", waitID, r.dispatchProject)
	}
	if r.reportSender == nil {
		return false, fmt.Errorf("cannot deliver retained wait %s without a session sender", waitID)
	}
	if err := r.reportSender(ctx, notify.Message{Target: session, SourceSession: dispatch.DaemonSession(r.dispatchProject),
		Text: text, IdempotencyKey: record.OutboxPublishKey(row.ID, row.CreatedAt), LiveOnly: true}); err != nil {
		return false, err
	}
	return true, nil
}

type retainedWaitStart struct {
	plan    *dispatch.TaskImportPlan
	attempt *dispatch.TaskImportAttempt
	session string
}

func (r *outbox) readRetainedWaitWord(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest) (*retainedWaitStart, error) {
	if payload.Op != "start" || payload.WaitID == "" || payload.Role == claim.RoleArchitect {
		return nil, nil
	}
	stage, err := store.ReadTaskWorkflowImport(ctx, r.pool, row.Issue)
	if err != nil || stage.ID == "" {
		return nil, err
	}
	if !stage.Imported {
		return nil, wait.Routine(wait.Errorf("the word of wait %s waits for the task import of %s", payload.WaitID, row.Issue))
	}
	var converted dispatch.TaskWorkflowImport
	if err := json.Unmarshal(stage.Payload, &converted); err != nil {
		return nil, err
	}
	run, err := store.ReadOnly(ctx, r.pool, "read the run of a retained wait", func(ctx context.Context, tx pgx.Tx) (store.LegacyTaskRun, error) {
		var run store.LegacyTaskRun
		var kept json.RawMessage
		err := tx.QueryRow(ctx, `select to_jsonb(r) from retained_runs r where issue = $1 and declared_wait->>'id' = $2`,
			row.Issue, payload.WaitID).Scan(&kept)
		if errors.Is(err, pgx.ErrNoRows) {
			return run, nil
		}
		if err == nil {
			err = json.Unmarshal(kept, &run)
		}
		return run, err
	})
	if err != nil {
		return nil, err
	}
	read := &retainedWaitStart{}
	attempt := findImportAttempt(converted.Attempts, run.ID(row.Issue))
	if run.Wait != nil && attempt != nil && len(attempt.Launches) != 0 && converted.Plan != nil {
		read.plan, read.attempt, read.session = converted.Plan, attempt, run.Wait.Session
	}
	return read, nil
}

func (r *outbox) retainedWaitWord(ctx context.Context, row record.OutboxRow, payload record.SuperviseRequest, read *retainedWaitStart) error {
	var told bool
	if read.plan != nil {
		var err error
		told, err = r.tellRetainedWorker(ctx, row, *read.plan, *read.attempt, payload.WaitID, read.session, payload.Task)
		if err != nil {
			return err
		}
	}
	r.log.Info("outbox word of a wait from before the task import; nothing was started", "row", row.ID, "issue", row.Issue,
		"wait", payload.WaitID, "role", payload.Role, "told", told)
	return nil
}
