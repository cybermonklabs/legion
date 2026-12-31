package main

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/processes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	dispatchversions "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

const versionPassDeferredLine = "dispatch: version pass deferred"

type versionPassWaits struct {
	first, busy, idle time.Duration
}

func versionPassWaitsOf(boot bootConfig) versionPassWaits {
	if interval := boot.VersionPassInterval; interval > 0 {
		return versionPassWaits{first: interval, busy: interval, idle: interval}
	}
	return versionPassWaits{first: 30 * time.Second, busy: 2 * time.Second, idle: 30 * time.Second}
}

func versionPassGate(ctx context.Context, q dispatchversions.Querier) ([]string, error) {
	lacking, err := processes.LackingVersionForms(ctx, q)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(lacking))
	for index, process := range lacking {
		names[index] = process.Build() + " instance " + process.ID
	}
	return names, nil
}

func (startup *startupState) startVersionPass() {
	if !startup.runner.allows(jobVersionPass) {
		return
	}
	if startup.boot.VersionPassOff {
		slog.Info(versionPassDeferredLine, "setting", "DISPATCH_VERSION_PASS", "value", "off")
		return
	}
	startup.runner.startJob(jobVersionPass, func() {
		runVersionPass(poolguard.WithTransactionTracking(startup.ctx), startup.database.Pool, versionPassWaitsOf(startup.boot), slog.Default())
	})
}

func runVersionPass(ctx context.Context, pool *store.Pool, waits versionPassWaits, logger *slog.Logger) {
	var waiting []string
	wait := waits.first
	for {
		if clock.Real().Sleep(ctx, wait) != nil {
			return
		}
		wait = waits.idle
		report, err := dispatchversions.Pass(ctx, pool, versionPassGate, store.ExecLockWait, docs.TryLockDocumentRoom, dispatchversions.DefaultPassLimits, logger)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			logger.Error("dispatch: version pass failed", "error", err)
		default:
			if !slices.Equal(report.Waiting, waiting) && len(report.Waiting) > 0 {
				logger.Info("dispatch: version pass waits for every live process to read delta rows", "waiting", report.Waiting)
			}
			waiting = report.Waiting
			if report.Changed > 0 || report.SweepMarked > 0 || report.Failed > 0 {
				logger.Info("dispatch: version pass", "documents", report.Documents, "changed", report.Changed,
					"repointed", report.Repointed, "skipped", report.Skipped, "failed", report.Failed,
					"owed_left", report.OwedLeft, "sweep_marked", report.SweepMarked)
			}
			if finished := report.FinishedSweep; finished != nil {
				logger.Info("dispatch: version pass sweep finished", "marked", finished.Marked, "left", finished.Left)
			}
			if report.Changed > 0 || report.ClaimableLeft > 0 {
				wait = waits.busy
			}
			if report.OwedLeft > 0 {
				if left, counted, err := dispatchversions.CountLeft(ctx, pool); err != nil {
					if ctx.Err() != nil {
						return
					}
					logger.Error("dispatch: version pass could not count the rows it owes", "error", err)
				} else if counted {
					logger.Info("dispatch: version pass left", "rows", left)
				}
			}
		}
	}
}
