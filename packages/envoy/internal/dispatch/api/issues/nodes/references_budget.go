package nodes

import (
	"cmp"
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const referencesClosureBound = 2 * time.Second

func (s *Server) referencesClosureAllowance() time.Duration {
	return cmp.Or(s.ReferencesBound, referencesClosureBound)
}

func (s *Server) inClosureRead(ctx context.Context, options pgx.TxOptions, read func(context.Context, store.Queryer) error) error {
	bound := s.referencesClosureAllowance()
	started := s.Clock().Now()
	bounded, cancel := s.Clock().WithTimeout(ctx, bound+time.Second)
	defer cancel()
	err := graphkit.Of(s.Server).InSettingsReadWith(bounded, options, closureSettings, func(tx pgx.Tx) error {
		return read(bounded, closureBudget{tx: tx, clock: s.Clock(), started: started, bound: bound})
	})
	if err != nil && closureBoundHit(ctx, err) {
		return core.Errorf(apicode.ReferencesTimeout,
			"the issue's reference closure ran past its %s bound, so no reference was read; try again later", bound)
	}
	return err
}

func (s *Server) inClosureSnapshot(ctx context.Context, who model.Actor, issueKey string, read func(context.Context, store.Queryer, model.Actor) error) error {
	ctx = core.WithRequestViewer(ctx, who)
	return s.inClosureRead(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(ctx context.Context, q store.Queryer) error {
		ctx, err := access.SeenIssueV2(ctx, q, core.StepPath{"key": issueKey})
		if err != nil {
			return err
		}
		viewer, held := core.ViewerFrom(ctx)
		if !held {
			return core.ErrNoRequestViewer
		}
		who.Viewer = &viewer
		return read(ctx, q, who)
	})
}

func (s *Server) closureSummary(ctx context.Context, who model.Actor, issueKey string) (out, in refs.DirectionSummary, err error) {
	err = s.inClosureSnapshot(ctx, who, issueKey, func(ctx context.Context, q store.Queryer, who model.Actor) error {
		var err error
		out, in, err = refs.ClosureSummary(ctx, q, who, issueKey, projectSeen(ctx), summaryMentions, s.Deps.Origins)
		return err
	})
	return out, in, err
}

func (s *Server) closureDeliberate(ctx context.Context, who model.Actor, issueKey string) (out, in []refs.SummaryLink, err error) {
	err = s.inClosureSnapshot(ctx, who, issueKey, func(ctx context.Context, q store.Queryer, who model.Actor) error {
		var err error
		out, in, err = refs.ClosureDeliberate(ctx, q, who, issueKey, projectSeen(ctx), s.Deps.Origins)
		return err
	})
	return out, in, err
}

func (s *Server) closureMentions(ctx context.Context, who model.Actor, issueKey string, incoming bool, page core.PageQuery) (links []refs.SummaryLink, total int, err error) {
	err = s.inClosureSnapshot(ctx, who, issueKey, func(ctx context.Context, q store.Queryer, who model.Actor) error {
		var err error
		links, total, err = refs.ClosureMentions(ctx, q, who, issueKey, projectSeen(ctx), incoming, page.Offset, page.Limit, s.Deps.Origins)
		return err
	})
	return links, total, err
}

const summaryMentions = 50

const closureSettings = refs.ClosureTag + "select set_config('jit', 'off', true), set_config('plan_cache_mode', 'force_generic_plan', true)"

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

// WithOwnerReads holds a read as the tables' owner to what is left of the closure's bound.
func (b closureBudget) WithOwnerReads(ctx context.Context, rule store.OwnerRule, read func(store.Queryer) error) error {
	return store.AsOwnerIn(ctx, b.tx, rule, func(owner store.Queryer) error {
		if err := b.spend(ctx); err != nil {
			return err
		}
		return read(owner)
	})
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

func closureBoundHit(ctx context.Context, err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errClosureBudgetSpent) ||
		store.ReadCancellation(ctx, err) == store.TimedOut
}
