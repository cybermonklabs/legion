package store

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// parkedTaskEndsTable is the table the way back of 20270101215502_outbox_first_attempt moves each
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

// RestoreParkedTaskEndsAtBoot puts back every task end of the pool's project that the way back of
// the first-attempt column parked, which a roll-forward finds in outbox_task_finished_parked. The
// daemons of several projects can share one database, and each may roll forward at its own time, so
// a boot puts back only its own project's rows (the project of a row is the key prefix of its issue,
// as outbox.project reads it), deletes them from the table, and drops the table once no project's
// row is left in it. The boot runs it after its migrations and before any outbox runner starts.
// Where the table is absent, as on every boot that follows no such rollback, it costs one catalog
// read and does nothing. Otherwise it puts the rows back in one transaction that first takes the
// exclusive tree barrier. That barrier takes the lock legion.apply_fact, which is one lock for the
// whole database (legion_take_exclusive), so boots on one database run this transaction one after
// the other, whether their daemons serve one project or two. Under that lock the transaction reads
// pg_class again, and a boot that waited for another finds the table dropped, or its own rows gone,
// and puts nothing back. Otherwise it inserts each parked row of its project into the outbox as it
// was parked, under its own id, and deletes it from the table, so each row comes back once. A parked
// row keeps its id: outbox.id draws from outbox_id_seq, which no code sets back, so no row queued
// since holds it. A row whose pause is gone comes back unheld rather than stop the boot. A row whose
// issue or root is gone comes back as it was, and the boot goes on; the outbox then runs it as any
// task end that has no architect: its route read finds no issue or root (internal/daemon's
// errNoticeUnroutable), and the end stays queued for the role (keepTaskEnd) and is offered again on
// its backoff.
func RestoreParkedTaskEndsAtBoot(ctx context.Context, pool *Pool) ([]ParkedTaskEnd, error) {
	parked, err := ReadOnly(ctx, pool, "look for task ends a rollback set aside", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		var present bool
		err := tx.QueryRow(ctx, `select to_regclass($1) is not null`, parkedTaskEndsTable).Scan(&present)
		return present, err
	})
	if err != nil {
		return nil, fmt.Errorf("look for task ends a rollback set aside: %w", err)
	}
	if !parked {
		return nil, nil
	}
	project := pool.Project()
	if project == "" {
		return nil, fmt.Errorf("put back the task ends a rollback set aside: the pool serves no project")
	}
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	var restored []ParkedTaskEnd
	err = TransactScoped(ctx, pool, "put back the task ends a rollback set aside", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		restored = nil
		// The barrier holds legion.apply_fact. A read of pg_class under this statement's snapshot
		// sees a drop that another boot committed while this one waited for that lock.
		var still bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from pg_class
			where relname = $1 and relnamespace = (select oid from pg_namespace where nspname = current_schema()))`,
			parkedTaskEndsTable).Scan(&still); err != nil {
			return fmt.Errorf("read whether the task ends a rollback set aside are still set aside: %w", err)
		}
		if !still {
			return nil
		}
		columns, err := parkedTaskEndColumns(ctx, tx)
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, restoreParkedTaskEnds(columns), project)
		if err != nil {
			return fmt.Errorf("put the task ends set aside back into the outbox: %w", err)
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
			return fmt.Errorf("put the task ends set aside back into the outbox: %w", err)
		}
		if _, err := tx.Exec(ctx, `delete from `+parkedTaskEndsTable+` where split_part(issue, '-', 1) = $1`, project); err != nil {
			return fmt.Errorf("delete the task ends put back from the table of task ends set aside: %w", err)
		}
		var left bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from `+parkedTaskEndsTable+`)`).Scan(&left); err != nil {
			return fmt.Errorf("read whether another project's task ends stay set aside: %w", err)
		}
		if left {
			return nil
		}
		if _, err := tx.Exec(ctx, `drop table `+parkedTaskEndsTable); err != nil {
			return fmt.Errorf("drop the table of task ends set aside: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("put back the task ends a rollback set aside: %w", err)
	}
	return restored, nil
}

// parkedTaskEndColumns reads the columns that outbox and the parked table both have, in outbox's order:
// the way back made the table like outbox as it found it, so this is every column a parked row kept,
// also one that a migration after 20270101215502 added before that way back ran. A column that outbox
// gains after the rows were parked is not in the table, and a row put back takes its default. It
// leaves out what the outbox fills itself, a generated column or an identity always generated, as the
// ways back of the tables that keep removed rows do.
func parkedTaskEndColumns(ctx context.Context, tx pgx.Tx) ([]string, error) {
	rows, err := tx.Query(ctx, `select o.column_name from information_schema.columns o
		where o.table_schema = current_schema() and o.table_name = 'outbox' and o.is_generated = 'NEVER'
			and not (o.is_identity = 'YES' and o.identity_generation = 'ALWAYS')
			and exists (select 1 from information_schema.columns p
				where p.table_schema = o.table_schema and p.table_name = $1 and p.column_name = o.column_name)
		order by o.ordinal_position`, parkedTaskEndsTable)
	if err != nil {
		return nil, fmt.Errorf("read the columns of the task ends set aside: %w", err)
	}
	columns, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the columns of the task ends set aside: %w", err)
	}
	if !slices.Contains(columns, "id") || !slices.Contains(columns, "payload") {
		return nil, fmt.Errorf("the task ends set aside share no id and payload with outbox: %v", columns)
	}
	return columns, nil
}

// restoreParkedTaskEnds inserts each parked row of the project $1 into the outbox with every column
// it shares with the outbox, and gives back each row it inserted, in the order of its id. A row whose
// pause is gone comes back unheld.
func restoreParkedTaskEnds(columns []string) string {
	names := make([]string, len(columns))
	values := make([]string, len(columns))
	for at, column := range columns {
		names[at] = pgx.Identifier{column}.Sanitize()
		values[at] = "parked." + names[at]
		if column == "held_by_pause" {
			values[at] = "(select pause.id from project_pauses pause where pause.id = parked.held_by_pause)"
		}
	}
	return `with back as (
	insert into outbox (` + strings.Join(names, ", ") + `)
	select ` + strings.Join(values, ", ") + `
	from ` + parkedTaskEndsTable + ` parked
	where split_part(parked.issue, '-', 1) = $1
	order by parked.id
	returning id, kind, issue, payload)
select id, kind, issue, payload from back order by id`
}
