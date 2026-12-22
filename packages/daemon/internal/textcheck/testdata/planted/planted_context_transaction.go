package daemon

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// plantedWrapper runs write in a transaction, as the outbox's settling does: write is a body all the
// same.
func plantedWrapper(ctx context.Context, pool *store.Pool, write func(context.Context, pgx.Tx) error) error {
	return store.Transact(ctx, pool, write)
}

func plantedMixed(ctx context.Context, pool *store.Pool, r *http.Request) error {
	listing := ctx
	if err := plantedWrapper(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(listing, "select 1") // L19 reported: R4, a context from outside a body a wrapper runs
		return err
	}); err != nil {
		return err
	}
	if _, err := store.ReadOnly(ctx, pool, "read the planted row", func(ctx context.Context, tx pgx.Tx) (int, error) {
		var n int
		err := tx.QueryRow(listing, "select 1").Scan(&n) // L20 reported: R4, a context from outside a ReadOnly body
		return n, err
	}); err != nil {
		return err
	}
	if err := pool.PG().Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		if _, err := tx.Exec(listing, pg.Read("select 1")); err != nil { // L32 reported: R4, a context from outside a typed body
			return err
		}
		_, err := tx.Exec(ctx, pg.Read("select 1")) // a typed body's own context
		return err
	}); err != nil {
		return err
	}
	return store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(r.Context(), "select 1"); err != nil { // L16 reported: R4, the request's context
			return err
		}
		read := r.Context()
		if _, err := tx.Exec(read, "select 1"); err != nil { // L18 reported: R4, a local alias of the request's context
			return err
		}
		if _, err := tx.Exec(listing, "select 1"); err != nil { // L17 reported: R4, a context from outside the body
			return err
		}
		settled, settle := intake.OpenSettlers(ctx)
		if _, err := tx.Exec(settled, "select 1"); err != nil { // the first result of a derivation of the body's own
			return err
		}
		if err := settle(settled, tx); err != nil { // the same derived context, passed on
			return err
		}
		if err := func() error {
			_, err := tx.Exec(listing, "select 1") // L21 reported: R4, a literal called at once, which runs before the commit
			return err
		}(); err != nil {
			return err
		}
		defer func() { plantedNote(listing) }() // L22 reported: R4, a deferred literal, which runs before the commit
		func() { plantedNote(ctx) }()           // a nested literal passing the body's own context
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, "select 1") // a nested body's own context
			return err
		}); err != nil {
			return err
		}
		pg.OnCommit(ctx, func() { plantedNote(listing) }) // a hook, which runs once the commit is over
		_, err := tx.Exec(ctx, "select 1")                // the body's own context
		return err
	})
}

// plantedNote takes a context, as a call inside a body does.
func plantedNote(ctx context.Context) { _ = ctx.Err() }

// plantedOther is a context from outside every body.
var plantedOther = context.Background()

func plantedNamedBody(ctx context.Context, tx pgx.Tx) (int, error) {
	var n int
	err := tx.QueryRow(plantedOther, "select 1").Scan(&n) // L23 reported: R4, a named function given where a body goes
	return n, err
}

func plantedNamedOwner(ctx context.Context, pool *store.Pool) error {
	_, err := store.ReadOnly(ctx, pool, "read the planted named body", plantedNamedBody)
	return err
}
