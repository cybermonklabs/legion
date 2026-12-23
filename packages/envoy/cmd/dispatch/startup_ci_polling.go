package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

// runLegacyCIPolling owns both of the legacy loops and the verify watch. A new legacy session gets
// a fresh watch; a discarded event-serving interval cannot leave the old watch following NATS.
func (s *startupState) runLegacyCIPolling(ctx context.Context, record githubreads.Recorder) {
	var stop func()
	defer func() {
		if stop != nil {
			stop()
		}
	}()
	firstTick := duty.TickAfterInterval
	if s.boot.CIReconcileAtStart {
		firstTick = duty.TickAtStart
	}
	for ctx.Err() == nil {
		serving, err := cievents.Serving(ctx, s.database.Pool)
		if err != nil && ctx.Err() == nil {
			slog.Error("dispatch: read CI serving mode", "error", err)
		}
		switch {
		case err != nil || serving:
			if stop != nil {
				stop()
				stop = nil
				firstTick = duty.TickAtStart
			}
		case stop == nil:
			watch := newCIVerifyWatch()
			r, err := ciReconciler(s.natsClient, s.database, s.appCfg, s.boot.GitHubAPIBase, s.boot.VerdictAppID,
				s.ciReconcileInterval, s.ciInstance, s.gitHubCalls, watch)
			if err != nil {
				slog.Error("dispatch: open legacy CI polling", "error", err)
			} else if r != nil {
				r.GitHubReads, r.PassDeadline, r.VerifyLeases = record, s.boot.CIReconcilePassDeadline, s.leases.ciVerify
				runCtx, cancel := context.WithCancel(ctx)
				tick := firstTick
				var stopped sync.WaitGroup
				stopped.Go(func() { duty.RunLeased(runCtx, s.leases.ciReconcile, cireconcile.Lease, s.ciReconcileInterval, tick, r.Pass) })
				stopped.Go(func() { duty.RunWoken(runCtx, duty.WokenLoop{MinGap: cireconcile.VerifyInterval, Pass: r.Verify}) })
				s.ciPollingActive.Store(true)
				stop = func() {
					cancel()
					stopped.Wait()
					endCIVerifyWatch(watch.End, time.Time{})
					s.ciPollingActive.Store(false)
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-s.wakes.ciServing:
		}
	}
}
