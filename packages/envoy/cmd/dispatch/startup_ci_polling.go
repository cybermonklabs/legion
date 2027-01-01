package main

import (
	"cmp"
	"context"
	"log/slog"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

func (s *startupState) startCIVerify(ctx context.Context) (stop func()) {
	watch := newCIVerifyWatch()
	r, err := ciReconciler(s.natsClient, s.database, s.appCfg, s.boot.GitHubAPIBase, s.boot.VerdictAppID,
		s.gitHubCalls, s.gitHubConditional, watch, s.ciRecordClock)
	if err != nil {
		slog.Error("dispatch: open CI verify", "error", err)
	}
	if r == nil {
		return func() {}
	}
	r.VerifyLeases, r.VerifyEvery = s.leases.jobs[jobCIVerify], s.boot.LeaseInterval
	runCtx, cancel := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		duty.RunWoken(runCtx, duty.WokenLoop{MinGap: cmp.Or(s.boot.LeaseInterval, cireconcile.VerifyInterval), Pass: r.Verify})
	}()
	return func() {
		cancel()
		<-stopped
		endCIVerifyWatch(clock.Real(), watch.End, s.exitDeadline)
	}
}
