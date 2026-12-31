package pg

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// WaysBack runs fn in one read-committed transaction under the schema lock, on a session of its
// own, as Migrate runs a migration: a rollback's ways back are migrations run backwards. The pool's
// own leader gate does not apply; fn holds the daemons off itself, with HoldDaemonsOff, which takes
// each project's daemon lock and leader gate for the transaction. An error of fn rolls the whole
// transaction back, and a commit whose reply is lost returns ErrCommitOutcomeUnknown unless the
// server says the transaction committed or aborted.
func (p *Pool) WaysBack(ctx context.Context, fn func(ctx context.Context, tx *MigrationTx) error) error {
	ctx = InClass(ctx, ClassBoot)
	session, err := p.Session(ctx)
	if err != nil {
		return err
	}
	defer session.release(ctx, "ways back")
	return session.MigrateUngated(ctx, fn)
}

// ReadWaysBack runs fn in a read-only repeatable-read transaction that takes no advisory lock, only
// the read locks of its queries: the plan of a rollback, which is safe while daemons run.
func (p *Pool) ReadWaysBack(ctx context.Context, fn func(ctx context.Context, tx *MigrationTx) error) error {
	ctx = InClass(ctx, ClassBoot)
	return TransactRaw(ctx, begins{p}, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, &MigrationTx{tx: tx})
	})
}

// ExecStatement runs one statement of a way back by the extended protocol, which refuses a text of
// more than one statement (42601): a statement the runner's split misread runs as nothing, never as
// two.
func (t *MigrationTx) ExecStatement(ctx context.Context, sql string) (pgconn.CommandTag, error) {
	return t.tx.Conn().PgConn().ExecParams(ctx, sql, nil, nil, nil, nil).Close()
}
