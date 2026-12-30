package logindb

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const rollbackLimit = time.Second

// InTx runs fn in a transaction whose statements find no name but those of pg_catalog without its schema.
// It commits where fn answers true and no error. A rollback that gets no answer ends after a second, and
// pgx then closes its connection.
func InTx(ctx context.Context, pool *pgxpool.Pool, options pgx.TxOptions, fn func(pgx.Tx) (commit bool, err error)) error {
	tx, err := pool.BeginTx(ctx, options)
	if err != nil {
		return fmt.Errorf("logindb: begin: %w", err)
	}
	defer func() {
		ending, cancel := context.WithTimeout(ctx, rollbackLimit)
		defer cancel()
		_ = tx.Rollback(ending)
	}()
	if _, err := tx.Exec(ctx, `set local search_path = pg_catalog, pg_temp`); err != nil {
		return fmt.Errorf("logindb: set the search path: %w", err)
	}
	commit, err := fn(tx)
	if err != nil || !commit {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("logindb: commit: %w", err)
	}
	return nil
}
