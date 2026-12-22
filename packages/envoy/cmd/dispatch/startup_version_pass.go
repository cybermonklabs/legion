package main

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	dispatchversions "github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/poolguard"
)

// versionPassDeferredLine is the line a process logs once at boot when DISPATCH_VERSION_PASS=off
// keeps it from starting the version pass.
const versionPassDeferredLine = "dispatch: version pass deferred"

// versionPassWaits are the version pass's three waits: before its first call, after a call that
// changed rows or left owed documents no live claim holds, and after any other call. A failed
// document's claim holds for minutes, so a pass with nothing it can take waits the long wait
// rather than every process polling it.
type versionPassWaits struct {
	first, busy, idle time.Duration
}

// versionPassWaitsOf is a deployment's waits, or DISPATCH_TEST_VERSION_PASS_INTERVAL in place of
// all three.
func versionPassWaitsOf(boot bootConfig) versionPassWaits {
	if interval := boot.VersionPassInterval; interval > 0 {
		return versionPassWaits{first: interval, busy: interval, idle: interval}
	}
	return versionPassWaits{first: 30 * time.Second, busy: 2 * time.Second, idle: 30 * time.Second}
}

// versionPassGate names each live process of a build that reads no delta row
// (processes.LackingVersionForms) by its build and its instance.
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

// startVersionPass starts the version pass (versions.Pass) on the shared pool, unless
// DISPATCH_VERSION_PASS=off defers it. It takes no lease: the claims on the owed documents and the
// lock of the sweep's row keep two processes off the same work, so every process runs it.
func startVersionPass(ctx context.Context, boot bootConfig, database *store.Store, logger *slog.Logger) {
	if boot.VersionPassOff {
		logger.Info(versionPassDeferredLine, "setting", "DISPATCH_VERSION_PASS", "value", "off")
		return
	}
	// Timer that stays.
	go runVersionPass(poolguard.WithTransactionTracking(ctx), database.Pool, versionPassWaitsOf(boot), logger)
}

// runVersionPass calls versions.Pass after each of waits until ctx ends, with the fleet as its gate
// (versionPassGate), and logs what each call did. While documents are owed it takes the hourly
// count of the rows the pass still owes (versions.CountLeft), which at most one process an hour
// makes.
func runVersionPass(ctx context.Context, pool *store.Pool, waits versionPassWaits, logger *slog.Logger) {
	var waiting []string
	timer := time.NewTimer(waits.first)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		wait := waits.idle
		report, err := dispatchversions.Pass(ctx, pool, versionPassGate, dispatchversions.DefaultPassLimits, logger)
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
		timer.Reset(wait)
	}
}
