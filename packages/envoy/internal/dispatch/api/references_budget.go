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
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const referencesClosureBound = 2 * time.Second

func (s *server) referencesClosureAllowance() time.Duration {
	return cmp.Or(s.ReferencesBound, referencesClosureBound)
}

func (s *server) inClosureRead(ctx context.Context, who model.Actor, issueKey string) (refs.References, error) {
	bound := s.referencesClosureAllowance()
	started := s.Clock().Now()
	ctx, cancel := s.Clock().WithTimeout(ctx, bound+time.Second)
	defer cancel()
	var references refs.Prepared[refs.References]
	err := s.InSettingsRead(ctx, closureSettings, func(tx pgx.Tx) error {
		var err error
		references, err = refs.PrepareClosure(ctx, closureBudget{tx: tx, clock: s.Clock(), started: started, bound: bound}, who, issueKey, s.Deps.Origins)
		return err
	})
	if err != nil {
		return refs.References{}, err
	}
	return references.Resolve(ctx, refs.ConversationsOf(ctx)), nil
}

const closureSettings = refs.ClosureTag + "select set_config('jit', 'off', true), set_config('plan_cache_mode', 'force_generic_plan', true)"

func (s *server) inJITOffRead(ctx context.Context, tag string, read func(tx pgx.Tx) error) error {
	return s.InSettingsRead(ctx, tag+"set local jit = off", read)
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
		return core.RefusedRow{Err: err}
	}
	return b.tx.QueryRow(ctx, sql, args...)
}

func (b closureBudget) spend(ctx context.Context) error {
	return setStatementBudget(ctx, b.tx, b.bound-b.clock.Now().Sub(b.started))
}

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
