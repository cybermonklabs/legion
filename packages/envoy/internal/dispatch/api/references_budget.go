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
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const referencesClosureBound = 2 * time.Second

func (s *server) referencesClosureAllowance() time.Duration {
	return cmp.Or(s.referencesBound, referencesClosureBound)
}

func (s *server) inClosureRead(ctx context.Context, who model.Actor, issueKey string) (refs.References, error) {
	bound := s.referencesClosureAllowance()
	started := s.clock().Now()
	ctx, cancel := s.clock().WithTimeout(ctx, bound+time.Second)
	defer cancel()
	var references refs.References
	err := s.inJITOffRead(ctx, refs.ClosureTag, func(tx pgx.Tx) error {
		var err error
		q := closureBudget{Tx: tx, clock: s.clock(), started: started, bound: bound}
		references, err = refs.Closure(ctx, q, who, issueKey, s.deps.Origins, projectSeen(ctx))
		return err
	})
	return references, err
}

func (s *server) inJITOffRead(ctx context.Context, tag string, read func(tx pgx.Tx) error) error {
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer func() {
		rollback, cancelRollback := context.WithTimeout(context.WithoutCancel(ctx), readRollbackBound)
		defer cancelRollback()
		_ = tx.Rollback(rollback)
	}()
	if _, err := tx.Exec(ctx, tag+"set local jit = off"); err != nil {
		return err
	}
	return read(tx)
}

type closureBudget struct {
	pgx.Tx
	clock   clock.Clock
	started time.Time
	bound   time.Duration
}

func (b closureBudget) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if err := b.spend(ctx); err != nil {
		return nil, err
	}
	return b.Tx.Query(ctx, sql, args...)
}

func (b closureBudget) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if err := b.spend(ctx); err != nil {
		return refusedRow{err: err}
	}
	return b.Tx.QueryRow(ctx, sql, args...)
}

func (b closureBudget) WithOwnerReads(ctx context.Context, rule store.OwnerRule, read func(store.Queryer) error) error {
	if err := b.spend(ctx); err != nil {
		return err
	}
	return store.AsOwnerIn(ctx, b.Tx, rule, read)
}

func (b closureBudget) remaining() time.Duration {
	return b.bound - b.clock.Now().Sub(b.started)
}

func (b closureBudget) spend(ctx context.Context) error {
	return setStatementBudget(ctx, b.Tx, b.remaining())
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
