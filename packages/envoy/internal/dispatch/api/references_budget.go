package api

import (
	"cmp"
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const referencesClosureBound = 2 * time.Second

func (s *server) referencesClosureAllowance() time.Duration {
	return cmp.Or(s.referencesBound, referencesClosureBound)
}

// context's deadline with none past the bound, and at that deadline pgx closes the connection (its
// default BuildContextWatcherHandler, as outbox/lease.go records) with only a cancel request,
// which may not arrive, to stop the server's statement. The context, a second past the bound,
// stays as the last guard, for a wait no statement_timeout covers, such as the begin's. The read's
// start, what is left of the bound, and the context's bound are all read on the server's clock
// (s.clock()), so a test whose server runs on a fake that stands still (clocktest.New) names each
// statement's budget exactly and knows that only a statement_timeout can end the read.
func (s *server) inClosureRead(ctx context.Context, who model.Actor, issueKey string) (refs.References, error) {
	bound := s.referencesClosureAllowance()
	started := s.clock().Now()
	ctx, cancel := s.clock().WithTimeout(ctx, bound+time.Second)
	defer cancel()
	var references refs.References
	err := s.inJITOffRead(ctx, refs.ClosureTag, func(tx pgx.Tx) error {
		var err error
		references, err = refs.Closure(ctx, closureBudget{tx: tx, clock: s.clock(), started: started, bound: bound}, who, issueKey, s.deps.Origins)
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
