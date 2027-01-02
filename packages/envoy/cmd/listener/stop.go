package main

import (
	"cmp"
	"context"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/listener/dispatchendpoints"
	"github.com/sjawhar/envoy/internal/listener/health"
	"github.com/sjawhar/envoy/internal/logging"
)

const (
	stopHTTPGrace   = 10 * time.Second
	stopClientDrain = 13 * time.Second
)

var stopHTTPGraceBuild string

func listenerStopHTTPGrace() time.Duration {
	return listenerBuildDuration("stopHTTPGraceBuild", stopHTTPGraceBuild, stopHTTPGrace)
}

func listenerStopBudget() time.Duration { return listenerStopHTTPGrace() + stopClientDrain }

type listenerParts struct {
	server         *http.Server
	profile        *http.Server
	client         *bus.Client
	caches         []health.Cache
	loops          []<-chan struct{}
	stopCheckWaits context.CancelFunc
	stopPasses     context.CancelFunc
	stopPushes     context.CancelFunc
	stopPrograms   context.CancelFunc
	endpoints      *dispatchendpoints.Endpoints
	stopIntake     context.CancelFunc
	intakeDone     <-chan struct{}
	stopMonitor    context.CancelFunc
	monitorDone    <-chan struct{}
	clock          clock.Clock
}

func exitListener(code int) {
	os.Exit(code)
}

func fatalListener(v ...any) {
	_ = log.Output(2, fmt.Sprint(v...))
	exitListener(1)
}

func shutdownListener(logger *logging.Logger, parts listenerParts) {
	deadline := time.Now().Add(listenerStopBudget())
	stopListener(logger, parts)
	eventline.StopBy(deadline)
	exitListener(1)
}

func stopListener(logger *logging.Logger, parts listenerParts) {
	for _, stop := range []context.CancelFunc{parts.stopCheckWaits, parts.stopIntake, parts.stopMonitor, parts.stopPasses} {
		if stop != nil {
			stop()
		}
	}
	ctx, cancel := clock.WithShownTimeout(cmp.Or(parts.clock, clock.Real()), context.Background(), listenerStopHTTPGrace())
	defer cancel()
	if parts.profile != nil {
		_ = parts.profile.Close()
	}
	if err := parts.server.Shutdown(ctx); err != nil {
		logger.Warn("http shutdown error", slog.String("error", err.Error()))
	}
	parts.endpoints.Stop(ctx)
	if parts.stopPrograms != nil {
		parts.stopPrograms()
	}
	if parts.monitorDone != nil && !closedWithin(ctx, parts.monitorDone) {
		logger.Warn("self-health monitor still running at shutdown")
	}
	if parts.intakeDone != nil && !closedWithin(ctx, parts.intakeDone) {
		logger.Warn("intake reader still running at shutdown")
	}
	if parts.stopPushes != nil {
		parts.stopPushes()
	}
	for _, done := range parts.loops {
		if !closedWithin(ctx, done) {
			logger.Warn("a background loop still running at shutdown")
		}
	}
	for _, c := range parts.caches {
		c.StopWatch()
	}
	if err := parts.client.Drain(stopClientDrain); err != nil {
		logger.Warn("nats drain error", slog.String("error", err.Error()))
	}
	logger.Info("envoy-listener shutdown complete")
}

func closedWithin(ctx context.Context, done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	case <-ctx.Done():
		select {
		case <-done:
			return true
		default:
			return false
		}
	}
}
