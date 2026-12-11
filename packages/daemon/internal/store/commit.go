package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// TxPool opens a transaction; the daemon's Pool and a raw pgx pool both satisfy it.
type TxPool = pg.BeginPool

func Transact(ctx context.Context, pool TxPool, write func(context.Context, pgx.Tx) error) error {
	return pg.TransactRaw(ctx, pool, pgx.TxOptions{}, write)
}

func TransactWith(ctx context.Context, pool TxPool, options pgx.TxOptions, write func(context.Context, pgx.Tx) error) error {
	return pg.TransactRaw(ctx, pool, options, write)
}

func ReadOnly[T any](ctx context.Context, pool TxPool, what string, read func(context.Context, pgx.Tx) (T, error)) (T, error) {
	var value, zero T
	var readErr error
	err := pg.TransactRaw(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		value, readErr = read(ctx, tx)
		return readErr
	})
	switch {
	case err == nil:
		return value, nil
	case readErr == nil:
		return zero, fmt.Errorf("%s: %w", what, err)
	default:
		return zero, err
	}
}
