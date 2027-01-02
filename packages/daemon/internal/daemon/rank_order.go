package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	legionclock "github.com/sjawhar/envoy/clock"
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

// readRankOrder reads Dispatch's order of the project once, within limit where it is not 0. Where the read gives no order,
// rereadRankOrder reads again.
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

// rereadRankOrder reads Dispatch's order of the project with a growing wait after a read that gave none, until one does.
// It sets no limit but the client's own, so it also brings an answer that was too slow for a pass.
func (w *workflowRuntime) rereadRankOrder(ctx context.Context) {
	clock := w.rankClock
	if clock == nil {
		clock = legionclock.Real()
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-w.rankWake:
		}
		for failures, given := 1, false; !given; failures++ {
			if clock.Sleep(ctx, backoff.Wait(rankRetryBase, failures)) != nil {
				return
			}
			var err error
			if given, err = w.takeRankOrder(ctx, 0); err != nil && ctx.Err() == nil {
				w.log.Warn("could not read Dispatch's order of the project again", "failures", failures, "error", err)
			}
		}
	}
}

func (w *workflowRuntime) takeRankOrder(ctx context.Context, limit time.Duration) (given bool, err error) {
	if w.dispatch == nil {
		return true, nil
	}
	reading, cancel := ctx, context.CancelFunc(func() {})
	if limit > 0 {
		reading, cancel = context.WithTimeout(ctx, limit)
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
