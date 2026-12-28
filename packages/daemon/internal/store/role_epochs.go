package store

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// RaiseRoleEpoch keeps epoch as the highest seen for role, in the transaction of the effect that rests on it.
// It returns a *supervise.SupersededError, and changes nothing, where the daemon has seen a higher one.
// An epoch of 0 is an answer that named none: it checks nothing and raises nothing.
func RaiseRoleEpoch(ctx context.Context, tx pgx.Tx, role string, epoch uint64) error {
	if epoch == 0 {
		return nil
	}
	if epoch > math.MaxInt64 {
		return fmt.Errorf("raise the epoch of role %s: %d does not fit a bigint", role, epoch)
	}
	var highest int64
	if err := tx.QueryRow(ctx, `insert into role_epochs (role, epoch) values ($1, $2)
		on conflict (role) do update set epoch = greatest(role_epochs.epoch, excluded.epoch)
		returning epoch`, role, int64(epoch)).Scan(&highest); err != nil {
		return fmt.Errorf("raise the epoch of role %s to %d: %w", role, epoch, err)
	}
	if uint64(highest) > epoch {
		return &supervise.SupersededError{Role: role, Epoch: epoch, Highest: uint64(highest)}
	}
	return nil
}

// HighestRoleEpoch is the highest epoch seen for role, or 0 where the daemon has seen none.
func (s *Store) HighestRoleEpoch(ctx context.Context, role string) (uint64, error) {
	var highest int64
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select epoch from role_epochs where role = $1`, role).Scan(&highest)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read the highest epoch seen for role %s: %w", role, err)
	}
	return uint64(highest), nil
}

func clearAtEpoch(ctx context.Context, tx pgx.Tx, c supervise.Claim) error {
	err := RaiseRoleEpoch(ctx, tx, string(c.Token), c.ClearedAtEpoch)
	var superseded *supervise.SupersededError
	if errors.As(err, &superseded) {
		return refusedRow(supervise.RuleSuperseded, "put claim %s: %w", c.Token, err)
	}
	return err
}
