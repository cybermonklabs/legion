package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

const (
	legacySubjectsMetric = "envoy_listener_legacy_subjects_total"
	startTimeMetric      = "envoy_listener_start_time_seconds"
)

const legacySubjectsLogLine = "listener legacy subjects"

const legacySubjectsLogInterval = time.Minute

func startLegacySubjectsLog(ctx context.Context, logger *logging.Logger, met *metrics.Registry, interval time.Duration) {
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			logger.Info(legacySubjectsLogLine,
				slog.Int64("at", time.Now().Unix()),
				slog.String("metrics", string(met.Text(legacySubjectsMetric, startTimeMetric))))
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}
