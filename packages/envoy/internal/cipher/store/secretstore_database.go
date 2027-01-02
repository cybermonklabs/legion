package store

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
)

func (s *Store) SecretStoreDatabase() secretstore.Database { return poolDatabase{s} }

type poolDatabase struct{ store *Store }

func (d poolDatabase) InTx(ctx context.Context, fn func(secretstore.Tx) error) error {
	return pgx.BeginTxFunc(ctx, d.store.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) error { return fn(poolTx{tx}) })
}

type poolTx struct{ tx pgx.Tx }

func (t poolTx) Exec(ctx context.Context, sql string, args ...any) error {
	_, err := t.tx.Exec(ctx, sql, args...)
	return err
}

func (t poolTx) QueryRow(ctx context.Context, sql string, args ...any) secretstore.Row {
	return t.tx.QueryRow(ctx, sql, args...)
}
