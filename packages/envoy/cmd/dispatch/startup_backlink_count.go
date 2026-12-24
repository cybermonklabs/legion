package main

import (
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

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
	identityMembership := state.wakes.backlinkIdentity
	loops.Go(func() {
		fallback := time.NewTicker(refs.BacklinkIdentityFallbackTick)
		defer fallback.Stop()
		refs.RunBacklinkIdentity(ctx, backlinks, identityMembership, fallback.C)
	})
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
	marks, marksMembers, sweepLeases := state.wakes.backlinkMarks, state.wakes.backlinkMarksMembers, state.leases.backlinkSweep
	loops.Go(func() {
		probe := time.NewTicker(refs.BacklinkProbeTick)
		defer probe.Stop()
		refs.RunBacklinkMarks(ctx, backlinks, marks, marksMembers, probe.C)
	})
	loops.Go(func() { refs.RunBacklinkFill(ctx, backlinks, passes) })
	loops.Go(func() { refs.RunBacklinkSweep(ctx, backlinks, sweepLeases) })
	return loops.Wait
}
