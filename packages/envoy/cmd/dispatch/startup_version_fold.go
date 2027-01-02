package main

import (
	"context"
	"log/slog"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	dispatchversions "github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/poolguard"
)

const versionFoldDeferredLine = "dispatch: version fold deferred"

func (startup *startupState) startVersionFold() {
	if !startup.runner.allows(jobVersionFold) {
		return
	}
	if startup.boot.VersionFoldOff {
		slog.Info(versionFoldDeferredLine, "setting", "DISPATCH_VERSION_FOLD", "value", "off")
		return
	}
	startup.runner.startJob(jobVersionFold, func() {
		runVersionFold(poolguard.WithTransactionTracking(startup.ctx), startup.database.Pool, versionPassWaitsOf(startup.boot), slog.Default())
	})
}

func runVersionFold(ctx context.Context, pool *store.Pool, waits versionPassWaits, logger *slog.Logger) {
	wait := waits.first
	for clock.Real().Sleep(ctx, wait) == nil {
		wait = waits.idle
		report, err := dispatchversions.Fold(ctx, pool, docs.TryLockDocumentRoom, textversions.StampFoldedSpecs, dispatchversions.DefaultFoldLimits, logger)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			logger.Error("dispatch: version fold failed", "error", err)
			continue
		}
		if report.Versions > 0 || report.Failed > 0 {
			logger.Info("dispatch: version fold", "documents", report.Documents, "sections", report.Sections, "versions", report.Versions,
				"skipped", report.Skipped, "failed", report.Failed, "left", report.Left)
		}
		if report.Versions > 0 {
			wait = waits.busy
		}
	}
}
