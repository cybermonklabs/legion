package waysback

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// sequence is a sequence of the database. A statement of the run can draw from any of them, whatever
// the grants of the run's role on it: a column's identity draws from its sequence with no grant on
// it, and a function with SECURITY DEFINER draws as the role that owns it.
type sequence struct {
	// name is the sequence's name as regclass prints it: quoted where it must be, and qualified
	// where the search path does not find it.
	name      string
	increment int64
	owner     string
	// altered says whether the run's role may alter the sequence: it owns it, or is a member of the
	// role that does.
	altered bool
}

// readSequences reads each sequence of the database but those of the system schemas and the
// temporary ones, which belong to the session that made them.
func readSequences(ctx context.Context, tx *pg.MigrationTx) ([]sequence, error) {
	rows, err := tx.Query(ctx, `select c.oid::regclass::text, s.seqincrement, pg_get_userbyid(c.relowner)::text, pg_has_role(c.relowner, 'USAGE')
		from pg_class c
		join pg_sequence s on s.seqrelid = c.oid
		join pg_namespace n on n.oid = c.relnamespace
		where c.relkind = 'S' and c.relpersistence <> 't'
			and n.nspname not in ('pg_catalog', 'information_schema') and n.nspname not like 'pg\_toast%'
		order by 1`)
	if err != nil {
		return nil, fmt.Errorf("read the sequences of the database: %w", err)
	}
	sequences, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (sequence, error) {
		var s sequence
		err := row.Scan(&s.name, &s.increment, &s.owner, &s.altered)
		return s, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the sequences of the database: %w", err)
	}
	return sequences, nil
}

// holdSequences makes each change that a statement of the run makes to a sequence a change of the
// run's transaction. PostgreSQL keeps what nextval and setval do to a sequence after the transaction
// that called them rolls back, and so a column's default that draws from one. An ALTER SEQUENCE that
// sets one of the sequence's parameters writes the sequence again, in storage the transaction owns:
// a rollback drops that storage and leaves the sequence as it stood, and a commit keeps it. The run
// alters each sequence to the increment it has, which leaves its value and its parameters as they
// were, and holds the lock of that ALTER until it ends, so no other session draws from the sequence
// while the run can still roll back.
func (r *runner) holdSequences(ctx context.Context, tx *pg.MigrationTx) (int, error) {
	if len(r.sequences) == 0 {
		return ExitDone, nil
	}
	r.at("the runner")
	var timeout string
	if err := tx.QueryRow(ctx, `select current_setting('lock_timeout')`).Scan(&timeout); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(ctx, `select set_config('lock_timeout', '2s', true)`); err != nil {
		return 0, err
	}
	for _, s := range r.sequences {
		_, err := tx.Exec(ctx, fmt.Sprintf("alter sequence %s increment by %d", s.name, s.increment))
		var pgErr *pgconn.PgError
		switch {
		case errors.As(err, &pgErr) && pgErr.Code == "55P03":
			r.refuse("another session holds sequence %s, and the run must hold it alone to take back what its statements do to it: stop every session that writes the database and run again", s.name)
			_, _ = fmt.Fprintf(r.out, "refused: %s\n", r.refusals[len(r.refusals)-1])
			return ExitRefused, nil
		case err != nil:
			return r.refusedBy(fmt.Sprintf("the run's hold of sequence %s", s.name), err)
		}
	}
	if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true)`, timeout); err != nil {
		return 0, err
	}
	return ExitDone, nil
}
