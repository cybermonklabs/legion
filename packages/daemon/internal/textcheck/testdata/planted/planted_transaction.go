package daemon

import (
	"context"
	"database/sql"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// plantedTypedAndPool implements pg.Tx, since no name clashes, and has the pool's own statements
// besides; plantedRawAndPool is the same shape over pgx.Tx.
type plantedTypedAndPool struct {
	pg.Tx
	*pg.Pool
}

type plantedRawAndPool struct {
	pgx.Tx
	*pg.Pool
}

// Each planted shadow type holds pg.Tx or pgx.Tx at depth 2 and, at depth 1, a field with a method
// of the same name and signature, which Go promotes in its place: the type implements the
// interface, and the method called is the shallower field's.
type plantedCopier interface {
	CopyFrom(ctx context.Context, table pg.Identifier, columns []string, src pg.CopyFromSource) (int64, error)
}

type plantedRawSQL interface {
	Exec(ctx context.Context, sql string, args ...any) (pg.CommandTag, error)
}

type plantedInnerTyped struct{ pg.Tx }

type plantedInnerRaw struct{ pgx.Tx }

type plantedShadowCopy struct {
	plantedCopier
	plantedInnerTyped
}

type plantedShadowStore struct {
	*store.Pool
	plantedInnerRaw
}

type plantedShadowRaw struct {
	plantedRawSQL
	plantedInnerRaw
}

var (
	_ pg.Tx  = plantedShadowCopy{}
	_ pgx.Tx = plantedShadowStore{}
	_ pgx.Tx = plantedShadowRaw{}
)

func plantedOwner(ctx context.Context, pool *store.Pool, raw *pgxpool.Pool, conn *pgx.Conn, tx pgx.Tx, typed pg.Tx,
	both plantedTypedAndPool, overRaw plantedRawAndPool, holder interface {
		pg.Tx
		ExecText(ctx context.Context, sql string, args ...any) (pg.CommandTag, error)
	}, shadowCopy plantedShadowCopy, shadowStore plantedShadowStore, shadowRaw plantedShadowRaw, q interface {
		QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	}, db *sql.DB) {
	_ = pgx.BeginFunc(ctx, raw, func(pgx.Tx) error { return nil }) // L1 reported: R1
	_, _ = pool.BeginTx(ctx, pgx.TxOptions{})                      // L2 reported: R2
	_, _ = raw.Acquire(ctx)                                        // L3 reported: R2
	_, _ = pool.Exec(ctx, "update issues set title = 'x'")         // L4 reported: R3
	_ = pool.QueryRow(ctx, "select count(*) from issues")          // L5 reported: R3, a read outside a transaction
	_ = pool.QueryRow(ctx, `select "nextval"('outbox_id_seq')`)    // L6 reported: R3
	_, _ = conn.Query(ctx, "select 1")                             // L7 reported: R3, on a connection
	_ = q.QueryRow(ctx, "select 1")                                // L8 reported: R3, through an interface
	exec := raw.Exec                                               // L10 reported: R3, a method value
	_ = exec
	_, _ = (*pgxpool.Pool).Exec(raw, ctx, "select 1")           // L11 reported: R3, a method expression
	_, _ = raw.Exec(struct{ context.Context }{ctx}, "select 1") // L12 reported: R3, a context of another type
	_, _ = db.ExecContext(ctx, "update issues set title = 'x'") // L13 reported: R3, database/sql
	_, _ = pg.TryLock(ctx, pool, pg.KeyMergeRead)               // L24 reported: R3
	_, _ = pg.Unlock(ctx, pool, pg.KeyMergeRead)                // L25 reported: R3
	lockLater := pg.TryLock                                     // L26 reported: R3, a function value
	_, _ = pool.PG().BeginRaw(ctx, pgx.TxOptions{})             // L27 reported: R2
	_, _ = pool.PG().QueryText(ctx, "select 1")                 // L28 reported: R3
	_ = pool.PG().QueryRowText(ctx, "select 1")                 // L29 reported: R3
	_, _ = pool.PG().ExecText(ctx, "select 1")                  // L30 reported: R3
	_ = lockLater
	_, _ = pg.TryLock(ctx, tx, pg.KeyMergeRead) // a lock in a transaction
	_, _ = db.Conn(ctx)                         // L14 reported: R2, database/sql
	_ = store.TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, "select count(*) from issues").Scan(new(int)) // inside the boundary
	})
	_, _ = tx.Begin(ctx)                                                             // a savepoint
	_, _ = tx.Exec(ctx, "update issues set title = 'x'")                             // a statement in a transaction
	_, _ = typed.Exec(ctx, pg.Write("update issues set title = 'x'"))                // a typed statement
	_, _ = typed.Query(ctx, pg.Read("select 1"))                                     // a typed read
	_ = conn.PgConn().StartPipeline(ctx)                                             // L31 reported: R3, pgconn's pipeline
	_, _ = both.ExecText(ctx, "update issues set title = 'x'")                       // L33 reported: R3, the pool's statement on a receiver that implements pg.Tx
	_, _ = holder.ExecText(ctx, "update issues set title = 'x'")                     // L34 reported: R3, through an interface that holds pg.Tx
	_, _ = both.BeginRaw(ctx, pgx.TxOptions{})                                       // L35 reported: R2, the pool's opener on such a receiver
	_, _ = overRaw.ExecText(ctx, "update issues set title = 'x'")                    // L36 reported: R3, the same shape over pgx.Tx
	_, _ = shadowCopy.CopyFrom(ctx, pg.Identifier{"issues"}, []string{"title"}, nil) // L37 reported: R3, a COPY a depth-1 field shadows over pg.Tx
	_, _ = shadowStore.Exec(ctx, "update issues set title = 'x'")                    // L38 reported: R3, the pool's statement shadowing pgx.Tx's
	_ = shadowStore.QueryRow(ctx, "select count(*) from issues")                     // L39 reported: R3, the same, a read
	_, _ = shadowRaw.Exec(ctx, "update issues set title = 'x'")                      // L40 reported: R3, a raw-SQL interface at depth 1 over pgx.Tx
	_, _ = shadowCopy.Exec(ctx, pg.Write("update issues set title = 'x'"))           // a typed statement promoted from depth 2
}

func apply(ctx context.Context, raw *pgxpool.Pool) error { // a name the allowlist holds, in another package
	return pgx.BeginFunc(ctx, raw, func(pgx.Tx) error { return nil }) // L9 reported: R1
}
