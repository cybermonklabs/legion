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

const taskStateEntries = `jsonb_agg(jsonb_build_object('task_id', task.task, 'state', task.state) order by task.task)`

func (s *Postgres) queueTaskStates(ctx context.Context, tx pgx.Tx, issue string, generation uint64) error {
	if s.taskStatesEnqueue == nil || generation == 0 {
		return nil
	}
	// Workflow writers hold the apply-fact lock while reading the full set.
	// Without it, concurrent updates of different tasks could each miss the other.
	at := s.taskStatesNow()
	var payload json.RawMessage
	err := tx.QueryRow(ctx, `with superseded as (
		delete from outbox where issue = $1 and kind = $3 and (payload->>'plan_generation')::bigint <= $2
			and (lease_until is null or lease_until <= $4)
	)
	select case when not exists (
		select 1 from outbox where issue = $1 and kind = $3 and (payload->>'plan_generation')::bigint > $2
	) then (
		select jsonb_build_object('plan_generation', $2::bigint, 'tasks',
			coalesce(`+taskStateEntries+`, '[]'::jsonb))
		from plan_tasks task where task.issue = $1 and task.generation = $2
	) end`, issue, int64(generation), string(OutboxKindTaskStates), at).Scan(&payload)
	if err != nil {
		return fmt.Errorf("snapshot the task states of %s at generation %d: %w", issue, generation, err)
	}
	if payload == nil {
		return nil // A pending snapshot of a later generation already supersedes this one.
	}
	return s.taskStatesEnqueue(ctx, tx, OutboxRow{Issue: issue, Kind: OutboxKindTaskStates, Payload: payload, NextAt: at})
}

// previousTaskState locks the state the update replaces, so RETURNING can tell
// a state change from a place- or reason-only write on PostgreSQL before 18.
const previousTaskState = `with previous as materialized (
	select state from plan_tasks where issue = $1 and generation = $2 and task = $3 for update
) `

// QueueCurrentTaskStates runs at each project's boot before its outbox
// starts. A database migration would sample projects still running an older
// daemon, which could then change a task without ever publishing that change.
// A closed issue with no acknowledgement still needs its upgrade snapshot.
// A newer pending write takes precedence over the last confirmed payload:
// Dispatch may already have accepted it even if the daemon lost the reply.
func (s *Postgres) QueueCurrentTaskStates(ctx context.Context, tx pgx.Tx, project string, at time.Time) error {
	_, err := tx.Exec(ctx, `with snapshots as (
		select task.issue, task.generation,
			jsonb_build_object('plan_generation', task.generation, 'tasks',
				`+taskStateEntries+`) as payload
		from plan_tasks task join issues issue on issue.key = task.issue and issue.generation = task.generation
		where issue.project = $1 and task.generation > 0
		group by task.issue, task.generation
	), replacements as materialized (
		select snapshot.* from snapshots snapshot
		left join task_state_acknowledgements confirmed on confirmed.issue = snapshot.issue
		left join lateral (
			select payload, (payload->>'plan_generation')::bigint as generation
			from outbox where issue = snapshot.issue and kind = $2
				and ((payload->>'plan_generation')::bigint, id) > (coalesce(confirmed.generation, 0), coalesce(confirmed.seq, 0))
			order by generation desc, id desc limit 1
		) pending on true
		where coalesce(pending.payload, confirmed.snapshot) is distinct from snapshot.payload
			and coalesce(pending.generation, 0) <= snapshot.generation
	), superseded as (
		delete from outbox using replacements
		where outbox.issue = replacements.issue and kind = $2
			and (outbox.payload->>'plan_generation')::bigint <= replacements.generation
			and (lease_until is null or lease_until <= $3)
	) insert into outbox (kind, issue, payload, attempts, next_at, last_error)
	select $2, issue, payload, 0, $3, '' from replacements`, project, string(OutboxKindTaskStates), at)
	return err
}

// FinishTaskStateDelivery records only the payload Dispatch accepted, in the
// transaction that retires the delivery. A lease lost or a superseded reply
// tells us nothing about the contents Dispatch kept.
func FinishTaskStateDelivery(ctx context.Context, tx pgx.Tx, row OutboxRow, generation uint64, exact bool) error {
	finished, err := finishLease(ctx, tx, row.ID, row.LeaseToken)
	if err != nil || !finished || !exact {
		return err
	}
	_, err = tx.Exec(ctx, `insert into task_state_acknowledgements (issue, generation, seq, snapshot)
		values ($1, $2, $3, $4)
		on conflict (issue) do update set generation = excluded.generation, seq = excluded.seq, snapshot = excluded.snapshot
		where (task_state_acknowledgements.generation, task_state_acknowledgements.seq) < (excluded.generation, excluded.seq)`,
		row.Issue, int64(generation), row.ID, row.Payload)
	return err
}
