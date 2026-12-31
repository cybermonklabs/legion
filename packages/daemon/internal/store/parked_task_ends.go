package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// parkedTaskEndsTable is the table the way back of 20261231013533_outbox_first_attempt moves each
// queued task end into, since the release before cannot read one. No code of the release before
// names it.
const parkedTaskEndsTable = "outbox_task_finished_parked"

// ParkedTaskEnd is a row that a boot put back into the outbox from where a way back parked it, as
// the outbox stores it. The caller decodes it as the outbox decodes any row it runs.
type ParkedTaskEnd struct {
	ID      int64
	Kind    string
	Issue   string
	Payload []byte
}

// RestoreParkedTaskEndsAtBoot puts back every task end that the way back of the first-attempt
// column parked, which a roll-forward finds in outbox_task_finished_parked, and drops that table.
// The boot runs it after its migrations and before any outbox runner starts. Where the table is
// absent, as on every boot that follows no such rollback, it costs one catalog read and does
// nothing. Otherwise it puts the rows back in one transaction that first takes the exclusive tree
// barrier. That barrier takes the lock legion.apply_fact, which is one lock for the whole database
// (legion_take_exclusive), so boots on one database run this transaction one after the other,
// whether their daemons serve one project or two. Under that lock the transaction reads pg_class
// again, and a boot that waited for another finds the table dropped and puts nothing back.
// Otherwise it inserts each parked row into the outbox as it was parked, under its own id, and
// drops the table, so the rows come back once. A parked row keeps its id: outbox.id draws from
// outbox_id_seq, which no code sets back, so no row queued since holds it. A row whose pause is
// gone comes back unheld rather than stop the boot. A row whose issue or root is gone comes back as
// it was, and the boot goes on; the outbox then runs it as any task end that has no architect: its
// route read finds no issue or root (internal/daemon's errNoticeUnroutable), and the end stays
// queued for the role (keepTaskEnd) and is offered again on its backoff.
func RestoreParkedTaskEndsAtBoot(ctx context.Context, pool *Pool) ([]ParkedTaskEnd, error) {
	parked, err := ReadOnly(ctx, pool, "look for task ends a rollback parked", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		var present bool
		err := tx.QueryRow(ctx, `select to_regclass($1) is not null`, parkedTaskEndsTable).Scan(&present)
		return present, err
	})
	if err != nil {
		return nil, fmt.Errorf("look for task ends a rollback parked: %w", err)
	}
	if !parked {
		return nil, nil
	}
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	var restored []ParkedTaskEnd
	err = TransactScoped(ctx, pool, "put back the task ends a rollback parked", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		restored = nil
		// The barrier holds legion.apply_fact. A read of pg_class under this statement's snapshot
		// sees a drop that another boot committed while this one waited for that lock.
		var still bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from pg_class
			where relname = $1 and relnamespace = (select oid from pg_namespace where nspname = current_schema()))`,
			parkedTaskEndsTable).Scan(&still); err != nil {
			return fmt.Errorf("read whether the parked task ends are still parked: %w", err)
		}
		if !still {
			return nil
		}
		rows, err := tx.Query(ctx, restoreParkedTaskEnds)
		if err != nil {
			return fmt.Errorf("put the parked task ends back into the outbox: %w", err)
		}
		for rows.Next() {
			var row ParkedTaskEnd
			if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
				rows.Close()
				return fmt.Errorf("read a task end put back: %w", err)
			}
			restored = append(restored, row)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return fmt.Errorf("put the parked task ends back into the outbox: %w", err)
		}
		if _, err := tx.Exec(ctx, `drop table `+parkedTaskEndsTable); err != nil {
			return fmt.Errorf("drop the table of parked task ends: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("put back the task ends a rollback parked: %w", err)
	}
	return restored, nil
}

// restoreParkedTaskEnds inserts each parked row into the outbox with every column the way back kept,
// and gives back each row it inserted, in the order of its id.
const restoreParkedTaskEnds = `with back as (
	insert into outbox (
		id, kind, issue, payload, attempts, next_at, last_error, created_at, lease_token, lease_until,
		held_by_pause, state_seq, state_at, state_tx, awaits_pod_since, first_publish, refusals, send_fault,
		first_attempt_at)
	select
		parked.id, parked.kind, parked.issue, parked.payload, parked.attempts, parked.next_at, parked.last_error,
		parked.created_at, parked.lease_token, parked.lease_until,
		(select pause.id from project_pauses pause where pause.id = parked.held_by_pause),
		parked.state_seq, parked.state_at, parked.state_tx, parked.awaits_pod_since, parked.first_publish, parked.refusals,
		parked.send_fault, parked.first_attempt_at
	from ` + parkedTaskEndsTable + ` parked
	order by parked.id
	returning id, kind, issue, payload)
select id, kind, issue, payload from back order by id`
