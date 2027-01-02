package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const (
	owedPassOrderLimit = 4 * time.Second
	listingOrderLimit  = time.Second
	rankRetryBase      = time.Second
)

func (w *workflowRuntime) readOrderForPass(ctx context.Context, limit time.Duration) {
	limit = cmp.Or(w.orderReadLimit, limit)
	if err := w.readRankOrder(ctx, limit); err != nil && ctx.Err() == nil {
		w.log.Warn("could not read Dispatch's order of the project before an admission pass, so the pass goes by the order the daemon has", "limit", limit, "error", err)
	}
}

func (w *workflowRuntime) readRankOrder(ctx context.Context, limit time.Duration) error {
	given, err := w.takeRankOrder(ctx, limit)
	if !given {
		select {
		case w.rankWake <- struct{}{}:
		default:
		}
	}
	return err
}

func (w *workflowRuntime) rereadRankOrder(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-w.rankWake:
		}
		w.readUntilOrdered(ctx)
	}
}

func (w *workflowRuntime) readUntilOrdered(ctx context.Context) {
	for failures, given := 1, false; !given; failures++ {
		if w.orderClock().Sleep(ctx, backoff.Wait(rankRetryBase, failures)) != nil {
			return
		}
		var err error
		if given, err = w.takeRankOrder(ctx, 0); err != nil && ctx.Err() == nil {
			w.log.Warn("could not read Dispatch's order of the project again", "failures", failures, "error", err)
		}
	}
}

func (w *workflowRuntime) orderClock() clock.Clock {
	if w.rankClock == nil {
		return clock.Real()
	}
	return w.rankClock
}

func (w *workflowRuntime) takeRankOrder(ctx context.Context, limit time.Duration) (given bool, err error) {
	if w.dispatch == nil {
		return true, nil
	}
	reading, cancel := ctx, context.CancelFunc(func() {})
	if limit > 0 {
		reading, cancel = w.orderClock().WithTimeout(ctx, limit)
	}
	work, err := w.dispatch.ProjectWork(reading, w.dispatchProject)
	cancel()
	read := intake.OrderRead{Work: work}
	switch {
	case dispatch.NoRouteAtV2(err):
		read.Failed, err = record.RankReasonNoRoute, nil
	case err != nil:
		err = fmt.Errorf("read Dispatch's order of %s: %w", w.dispatchProject, err)
		read.Failed = "Dispatch did not answer the read of the order: " + err.Error()
	default:
		given = work.Unread == nil || work.Ranks != nil
	}
	taken := store.TransactAdmission(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := w.admission.Apply(ctx, tx, read)
		return err
	})
	return given && taken == nil, errors.Join(err, taken)
}
