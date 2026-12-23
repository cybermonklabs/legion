package main

import (
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// startBacklinkCount starts the issue's backlink count kept in the background (refs,
// backlink_worker.go) and answers the wait for its loops. The test hold
// (DISPATCH_TEST_BACKLINK_HOLD_ISSUES) applies before any loop starts. The process registers its
// count definition before it serves, so its reads answer stored counts from its first request; a
// registration that fails is logged, and the identity timer registers it at its next tick. The
// daily sweep's lease connection is reserved whether or not DISPATCH_TEST_BACKLINK_WORKER=0 runs
// the sweep (startup_leases.go), and the mark loop's wake is registered with every other wake
// (configureWakes). Every way out of the boot after this waits for the loops before the pool
// closes.
func (state *startupState) startBacklinkCount() (waitBacklinks func()) {
	ctx, boot, database, backlinks := state.ctx, state.boot, state.database, state.backlinks
	if len(boot.BacklinkHoldIssues) > 0 {
		refs.HoldBacklinkIssues(boot.BacklinkHoldIssues)
		slog.Info("dispatch: the backlink count holds issues from being counted in this process",
			"setting", "DISPATCH_TEST_BACKLINK_HOLD_ISSUES", "issues", strings.Join(boot.BacklinkHoldIssues, ","))
	}
	if err := backlinks.Refresh(ctx); err != nil {
		slog.Error("dispatch: register the backlink count definition", "process", state.documentService.ProcessID(), "error", err)
	}
	var loops sync.WaitGroup
	// Per-process worker: it keeps this process's own definition.
	loops.Go(func() {
		ticker := time.NewTicker(refs.BacklinkIdentityTick)
		defer ticker.Stop()
		refs.RunBacklinkIdentity(ctx, backlinks, ticker.C)
	})
	// Per-process worker. The report runs whether or not the worker does, since a definition whose
	// process is alive must not be retired. The queue-age alert reads its line through a
	// log-based metric, word for word, so its logger is the server's text handler on stderr,
	// whatever the default logger is.
	reporter := refs.NewBacklinkReporter(backlinks, state.met, slog.New(slog.NewTextHandler(os.Stderr, nil)))
	loops.Go(func() {
		ticker := time.NewTicker(refs.BacklinkReportTick)
		defer ticker.Stop()
		refs.RunBacklinkReport(ctx, reporter, ticker.C)
	})
	if boot.BacklinkWorkerOff {
		slog.Info("dispatch: the backlink count's mark loop, fill and sweep are off in this process", "setting", "DISPATCH_TEST_BACKLINK_WORKER", "value", "0")
		return loops.Wait
	}
	passes := backlinkFillPasses(boot.BacklinkCountPasses, database.Pool.Sizes().Shared, slog.Default())
	marks, sweepLeases := state.wakes.backlinkMarks, state.leases.backlinkSweep
	// Woken loop.
	loops.Go(func() { refs.RunBacklinkMarks(ctx, backlinks, marks) })
	// Boot fill, started again by each registration of a definition this process did not hold.
	loops.Go(func() { refs.RunBacklinkFill(ctx, backlinks, passes) })
	// Timer that stays.
	loops.Go(func() { refs.RunBacklinkSweep(ctx, backlinks, sweepLeases) })
	return loops.Wait
}
