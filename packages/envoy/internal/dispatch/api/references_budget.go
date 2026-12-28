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
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const referencesClosureBound = 2 * time.Second

func (s *server) referencesClosureAllowance() time.Duration {
	return cmp.Or(s.referencesBound, referencesClosureBound)
}

type referenceDocumentRead func(context.Context, pgx.Tx, refs.References) error

func (s *server) inClosureRead(request context.Context, who model.Actor, issueKey string, page bool, documents referenceDocumentRead) (refs.References, error) {
	bound := s.referencesClosureAllowance()
	started := s.clock().Now()
	setup, cancelSetup := s.clock().WithTimeout(request, bound+time.Second)
	defer cancelSetup()
	var references refs.References
	var documentErr error
	err := s.inReferenceSnapshot(setup, request, true, func(ctx context.Context, tx pgx.Tx, viewer model.Viewer) error {
		// Charge opening the transaction to the closure as before. The target
		// lookup has the ordinary request deadline, like the graph lookup.
		left := bound - s.clock().Now().Sub(started)
		if left < time.Millisecond {
			return errClosureBudgetSpent
		}
		project, _, err := issueProject(ctx, tx, issueKey)
		if err != nil {
			return err
		}
		if project == "" || !viewerReads(viewer, project) {
			if !access.SeesEveryRow(viewer) {
				return errorf(apicode.IssueNotFound, "issue not found")
			}
			return pgx.ErrNoRows
		}
		q := closureBudget{Tx: tx, clock: s.clock(), started: s.clock().Now(), bound: left}
		ctx, cancel := s.clock().WithTimeout(ctx, left+time.Second)
		defer cancel()
		var subjects referenceSubjects
		read, err := s.readReferenceClosure(ctx, q, who, issueKey, page, &subjects, viewer)
		if err != nil {
			return err
		}
		if err := subjects.resolve(ctx, q, read, s.deps.Origins); err != nil {
			return err
		}
		if q.remaining() <= 0 {
			return errClosureBudgetSpent
		}
		references = read
		if documents != nil {
			// Keep the admitting snapshot and its viewer, but use the request's
			// ordinary deadline and error handling for the document loads.
			documentErr = documents(withHeldViewer(request, viewer), tx, read)
		}
		return nil
	})
	if err != nil {
		return refs.References{}, s.issueClosureError(err)
	}
	return references, documentErr
}

func resumeDocumentReads(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, "set local statement_timeout = default")
	return err
}

const closureSettings = refs.ClosureTag + "select set_config('jit', 'off', true), set_config('plan_cache_mode', 'force_generic_plan', true)"

func (s *server) inReferenceSnapshot(ctx, request context.Context, closure bool, read func(context.Context, pgx.Tx, model.Viewer) error) error {
	pool, err := s.readyPool()
	if err != nil {
		return err
	}
	var tx pgx.Tx
	if closure {
		tx, err = pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	} else {
		tx, err = pool.BeginReadWithoutJIT(ctx)
	}
	if err != nil {
		return err
	}
	defer func() {
		rollback, cancelRollback := context.WithTimeout(context.WithoutCancel(ctx), readRollbackBound)
		defer cancelRollback()
		_ = tx.Rollback(rollback)
	}()
	if err := limitToTransactionBound(ctx, tx); err != nil {
		return err
	}
	if closure {
		if _, err := tx.Exec(ctx, closureSettings); err != nil {
			return err
		}
	}
	request, viewer, err := snapshotViewerOf(request, tx)
	if err != nil {
		return err
	}
	return read(request, tx, viewer)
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
