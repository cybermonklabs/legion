package record

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// TaskStates is a snapshot taken in the same transaction as the plan changes.
// The outbox row ID orders it independently of the plan document's version.
type TaskStates struct {
	Generation uint64          `json:"plan_generation"`
	Tasks      json.RawMessage `json:"tasks"`
}

func (TaskStates) OutboxKind() OutboxKind { return OutboxKindTaskStates }

// PublishTaskStates sends snapshots through the project's normal outbox enqueue,
// which wakes the board lane on commit. Configure it before serving the workflow.
func (s *Postgres) PublishTaskStates(enqueue func(context.Context, pgx.Tx, OutboxRow) error, now func() time.Time) {
	s.taskStatesEnqueue, s.taskStatesNow = enqueue, now
}

func (s *Postgres) queueTaskStates(ctx context.Context, tx pgx.Tx, issue string, generation uint64) error {
	if s.taskStatesEnqueue == nil || generation == 0 {
		return nil
	}
	// Take the snapshot now rather than re-reading at delivery time: a step-free
	// attestation can change passed to done before the board lane gets to either.
	var payload json.RawMessage
	err := tx.QueryRow(ctx, `select jsonb_build_object('plan_generation', $2::bigint, 'tasks',
		coalesce(jsonb_agg(jsonb_build_object('task_id', task, 'state', state) order by task), '[]'::jsonb))
		from plan_tasks where issue = $1 and generation = $2`, issue, int64(generation)).Scan(&payload)
	if err != nil {
		return fmt.Errorf("snapshot the task states of %s at generation %d: %w", issue, generation, err)
	}
	return s.taskStatesEnqueue(ctx, tx, OutboxRow{Issue: issue, Kind: OutboxKindTaskStates, Payload: payload, NextAt: s.taskStatesNow()})
}

// previousTaskState locks the state the update replaces, so RETURNING can tell
// a state change from a place- or reason-only write on PostgreSQL before 18.
const previousTaskState = `with previous as materialized (
	select state from plan_tasks where issue = $1 and generation = $2 and task = $3 for update
) `

// QueueCurrentTaskStates runs at each project's boot before its outbox
// starts. A database migration would sample projects still running an older
// daemon, which could then change a task without ever publishing that change.
func (s *Postgres) QueueCurrentTaskStates(ctx context.Context, tx pgx.Tx, project string) error {
	_, err := tx.Exec(ctx, `with snapshots as (
		select task.issue,
			jsonb_build_object('plan_generation', task.generation, 'tasks',
				jsonb_agg(jsonb_build_object('task_id', task.task, 'state', task.state) order by task.task)) as payload
		from plan_tasks task join issues issue on issue.key = task.issue and issue.generation = task.generation
		where issue.project = $1 and task.generation > 0
		group by task.issue, task.generation
	) insert into outbox (kind, issue, payload, attempts, next_at, last_error)
	select $2, snapshot.issue, snapshot.payload, 0, now(), ''
	from snapshots snapshot
	left join lateral (
		select payload from outbox where issue = snapshot.issue and kind = $2 order by id desc limit 1
	) pending on true
	where pending.payload is distinct from snapshot.payload`, project, string(OutboxKindTaskStates))
	return err
}
