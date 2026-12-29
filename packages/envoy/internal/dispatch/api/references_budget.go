package api

import (
	"cmp"
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const referencesClosureBound = 2 * time.Second

func (s *server) referencesClosureAllowance() time.Duration {
	return cmp.Or(s.referencesBound, referencesClosureBound)
}

func (s *server) inClosureRead(ctx context.Context, read func(ctx context.Context, q store.Queryer) error) error {
	return s.inClosureReadWith(ctx, pgx.TxOptions{}, read)
}

func (s *server) inClosureReadWith(ctx context.Context, options pgx.TxOptions, read func(ctx context.Context, q store.Queryer) error) error {
	bound := s.referencesClosureAllowance()
	started := s.clock().Now()
	ctx, cancel := s.clock().WithTimeout(ctx, bound+time.Second)
	defer cancel()
	return s.inSettingsReadWith(ctx, options, closureSettings, func(tx pgx.Tx) error {
		return read(ctx, closureBudget{tx: tx, clock: s.clock(), started: started, bound: bound})
	})
}

const closureSettings = refs.ClosureTag + "select set_config('jit', 'off', true), set_config('plan_cache_mode', 'force_generic_plan', true)"

const jitOff = "set local jit = off"

func (s *server) inJITOffRead(ctx context.Context, tag string, read func(tx pgx.Tx) error) error {
	return s.inSettingsRead(ctx, tag+jitOff, read)
}

func (s *server) inSettingsRead(ctx context.Context, settings string, read func(tx pgx.Tx) error) error {
	return s.inSettingsReadWith(ctx, pgx.TxOptions{}, settings, read)
}

func (s *server) inSettingsReadWith(ctx context.Context, options pgx.TxOptions, settings string, read func(tx pgx.Tx) error) error {
	tx, err := s.beginWith(ctx, options)
	if err != nil {
		return err
	}
	defer func() {
		rollback, cancelRollback := context.WithTimeout(context.WithoutCancel(ctx), readRollbackBound)
		defer cancelRollback()
		_ = tx.Rollback(rollback)
	}()
	if _, err := tx.Exec(ctx, settings); err != nil {
		return err
	}
	return read(tx)
}

type closureBudget struct {
	tx      pgx.Tx
	clock   clock.Clock
	started time.Time
	bound   time.Duration
}

func (b closureBudget) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if err := b.spend(ctx); err != nil {
		return nil, err
	}
	return b.tx.Query(ctx, sql, args...)
}

func (b closureBudget) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if err := b.spend(ctx); err != nil {
		return refusedRow{err: err}
	}
	return b.tx.QueryRow(ctx, sql, args...)
}

func (b closureBudget) spend(ctx context.Context) error {
	return setStatementBudget(ctx, b.tx, b.bound-b.clock.Now().Sub(b.started))
}

type refusedRow struct{ err error }

func (r refusedRow) Scan(...any) error { return r.err }

var errClosureBudgetSpent = errors.New("the reference closure's budget has less than 1ms left")

func setStatementBudget(ctx context.Context, tx pgx.Tx, left time.Duration) error {
	milliseconds := left.Milliseconds()
	if milliseconds < 1 {
		return errClosureBudgetSpent
	}
	_, err := tx.Exec(ctx, refs.ClosureTag+"select set_config('statement_timeout', $1, true)", strconv.FormatInt(milliseconds, 10)+"ms")
	return err
}

func closureBoundHit(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errClosureBudgetSpent) ||
		store.ReadSQLState(err).Is(pgerrcode.QueryCanceled)
}
