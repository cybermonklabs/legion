package store

import (
	"context"
	"errors"
	"fmt"
	"math"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

// RaiseRoleEpoch keeps epoch as the highest seen for role, in the transaction of the effect that rests on it.
// It returns a *supervise.SupersededError, and changes nothing, where the daemon has seen a higher one.
// An epoch of 0 is an answer that named none: it checks nothing and raises nothing.
func RaiseRoleEpoch(ctx context.Context, tx pgx.Tx, role string, epoch uint64) error {
	if epoch == 0 {
		return nil
	}
	if err := fitsEpoch(role, epoch); err != nil {
		return err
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

// KeepRoleEpoch keeps epoch as the highest seen for role where it is higher than the one kept, and writes nothing
// otherwise. No effect rests on it: an effect compares with RaiseRoleEpoch in its own transaction.
func KeepRoleEpoch(ctx context.Context, pool *Pool, role string, epoch uint64) error {
	if err := fitsEpoch(role, epoch); err != nil {
		return err
	}
	if err := Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into role_epochs (role, epoch) values ($1, $2)
			on conflict (role) do update set epoch = excluded.epoch where role_epochs.epoch < excluded.epoch`, role, int64(epoch))
		return err
	}); err != nil {
		return fmt.Errorf("keep epoch %d of role %s: %w", epoch, role, err)
	}
	return nil
}

func fitsEpoch(role string, epoch uint64) error {
	if epoch > math.MaxInt64 {
		return fmt.Errorf("raise the epoch of role %s: %d does not fit a bigint", role, epoch)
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
