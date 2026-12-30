package main

import (
	"cmp"
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

func recordCIPollingJobs(runner *jobRunner) bool {
	reconcile := runner.recordJob(jobCIReconcile)
	verify := runner.recordJob(jobCIVerify)
	return reconcile || verify
}

func (s *startupState) runLegacyCIPolling(ctx context.Context, record githubreads.Recorder) func(time.Time) {
	const (
		retryMin = time.Second
		retryMax = 5 * time.Second
	)
	retryDelay := retryMin
	var retryTimer *time.Timer
	var stop func()
	var endWatch func(time.Time)
	defer func() {
		if retryTimer != nil {
			retryTimer.Stop()
		}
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
		if ctx.Err() != nil {
			return endWatch
		}
		retry := err != nil
		switch {
		case err != nil:
			slog.Error("dispatch: read CI serving mode", "error", err)
		case serving:
			if stop != nil {
				stop()
				stop = nil
				if ctx.Err() != nil {
					return endWatch
				}
				endWatch(time.Time{})
				endWatch = nil
				firstTick = duty.TickAtStart
			}
		case stop == nil:
			watch := newCIVerifyWatch(s.log)
			r, err := ciReconciler(s.natsClient, s.database, s.appCfg, s.boot.GitHubAPIBase, s.boot.VerdictAppID,
				s.ciReconcileInterval, s.ciInstance, s.gitHubCalls, s.gitHubConditional, watch, s.ciRecordClock, s.log)
			if err != nil {
				retry = true
				slog.Error("dispatch: open legacy CI polling", "error", err)
			} else if r != nil {
				r.GitHubReads, r.PassDeadline, r.VerifyLeases = record, s.boot.CIReconcilePassDeadline, s.leases.jobs[jobCIVerify]
				r.VerifyEvery = s.boot.LeaseInterval
				runCtx, cancel := context.WithCancel(ctx)
				var stopped sync.WaitGroup
				if s.runner.allows(jobCIReconcile) {
					tick := firstTick
					stopped.Go(func() {
						startup := clock.NewTicker(clock.Real(), s.ciReconcileInterval, tick == duty.TickAtStart)
						// The immediate test pass needs the process identity for its history row.
						if s.boot.CIReconcileAtStart && s.serving != nil {
							select {
							case <-s.serving:
							case <-runCtx.Done():
								startup.Stop()
								return
							}
						}
						r.RunReconcile(runCtx, s.leases.jobs[jobCIReconcile], s.wakes.ciReconcile, startup)
					})
				}
				if s.runner.allows(jobCIVerify) {
					stopped.Go(func() {
						duty.RunWoken(runCtx, duty.WokenLoop{MinGap: cmp.Or(s.boot.LeaseInterval, cireconcile.VerifyInterval), Pass: r.Verify})
					})
				}
				s.ciPollingActive.Store(true)
				stop = func() {
					cancel()
					stopped.Wait()
				}
				endWatch = func(exitDeadline time.Time) {
					endCIVerifyWatch(clock.Real(), watch.End, exitDeadline)
					s.ciPollingActive.Store(false)
				}
			}
		}
		var retryAt <-chan time.Time
		if retry {
			if retryTimer == nil {
				retryTimer = time.NewTimer(retryDelay)
			} else {
				retryTimer.Reset(retryDelay)
			}
			retryAt = retryTimer.C
			retryDelay = min(2*retryDelay, retryMax)
		} else {
			retryDelay = retryMin
		}
		select {
		case <-ctx.Done():
			return endWatch
		case <-s.wakes.ciServing:
			if retryAt != nil {
				retryTimer.Stop()
			}
		case <-retryAt:
		}
	}
	return endWatch
}
