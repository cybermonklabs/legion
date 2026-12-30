package pg

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// WaysBack runs fn in one read-committed transaction under the schema lock, on a session of its
// own, as Migrate runs a migration: a rollback's ways back are migrations run backwards, with every
// daemon of the database stopped, so no leader gate applies. An error of fn rolls the whole
// transaction back.
func (p *Pool) WaysBack(ctx context.Context, fn func(ctx context.Context, tx *MigrationTx) error) error {
	ctx = InClass(ctx, ClassBoot)
	session, err := p.Session(ctx)
	if err != nil {
		return err
	}
	defer session.release(ctx, "ways back")
	return session.MigrateUngated(ctx, fn)
}

// ReadWaysBack runs fn in a read-only repeatable-read transaction that takes no lock: the plan of a
// rollback, which is safe while daemons run.
func (p *Pool) ReadWaysBack(ctx context.Context, fn func(ctx context.Context, tx *MigrationTx) error) error {
	ctx = InClass(ctx, ClassBoot)
	return TransactRaw(ctx, begins{p}, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, &MigrationTx{tx: tx})
	})
}

// ExecStatement runs one statement of a way back.
func (t *MigrationTx) ExecStatement(ctx context.Context, sql string) (pgconn.CommandTag, error) {
	return t.tx.Exec(ctx, sql, pgx.QueryExecModeSimpleProtocol)
}
