package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5/pgxpool"
)

const clickHouseMigrationLockKey int64 = 0x4348534348454D41

const clickHouseKeyName = "the ClickHouse migration advisory lock"

func (s *Store) WithClickHouseMigrationKey(ctx context.Context, fn func(context.Context) error) error {
	if s == nil || s.Pool == nil {
		return errors.New("take " + clickHouseKeyName + ": store pool required")
	}
	return s.withSessionKey(ctx, clickHouseMigrationLockKey, clickHouseKeyName, func(ctx context.Context, _ *pgxpool.Conn) error {
		return fn(ctx)
	})
}
