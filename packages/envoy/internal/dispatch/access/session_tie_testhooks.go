//go:build testhooks

package access

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

var LockSessionTieForTest = lockSessionTie

// TieSession is TieSessionIn in a transaction of its own.
func TieSession(ctx context.Context, pool *store.Pool, session, login string, proof SessionProof) (newest bool, err error) {
	err = pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error {
		newest, err = TieSessionIn(ctx, tx, session, login, proof)
		return err
	})
	if err != nil {
		return false, fmt.Errorf("tie a session to its person: %w", err)
	}
	return newest, nil
}
