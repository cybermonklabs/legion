//go:build testhooks

package access

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var LockSessionTieForTest = lockSessionTie

// TieSession is TieSessionIn in a transaction of its own.
func TieSession(ctx context.Context, pool *store.Pool, session, login string) error {
	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		return TieSessionIn(ctx, tx, session, login)
	})
	if err != nil {
		return fmt.Errorf("tie a session to its person: %w", err)
	}
	return nil
}
