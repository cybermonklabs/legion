//go:build testhooks

package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/architecture"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
)

func (s bootTestSettings) skipsEmbedder() bool {
	if s.EmbedderOff {
		slog.Warn("dispatch: meaning search unavailable", "error", "DISPATCH_TEST_EMBEDDER_OFF=1")
	}
	return s.EmbedderOff
}

func (s bootTestSettings) poolOptions() []store.OpenOption {
	var options []store.OpenOption
	if s.PoolBudget > 0 {
		options = append(options, store.WithPoolBudget(s.PoolBudget))
	}
	if s.PoolIdle > 0 {
		options = append(options, store.WithMaxConnIdleTime(s.PoolIdle))
	}
	return options
}

func (s bootTestSettings) afterPoolOpen(pool *store.Pool) {
	if s.PoolBudget <= 0 {
		return
	}
	sizes := pool.Sizes()
	slog.Info("dispatch: pools scaled to the test connection budget", "budget", s.PoolBudget,
		"shared", sizes.Shared, "rooms", sizes.Rooms, "document_checks", sizes.DocumentChecks, "room_appends", sizes.RoomAppends, "leases", sizes.Leases,
		"outbox", sizes.Outbox, "compaction", sizes.Compaction, "text_trees", sizes.TextTrees, "horizon", sizes.Horizon)
}

func (s bootTestSettings) migrateWaitContext(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if s.MigrateWaitOnce {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, timeout)
}

func (s bootTestSettings) afterMigrateWaitPass(stop context.CancelFunc) {
	if s.MigrateWaitOnce {
		stop()
	}
}

func (s bootTestSettings) forcesSearchIndexBackground() bool { return s.SearchIndexBackground }

func (s bootTestSettings) skipsOwedIndexBuild() bool { return s.IndexBuildJobOff }

func (s bootTestSettings) runDeliveryReconcile(ctx context.Context, reconcile *delivery.Reconcile, leases duty.Leases) {
	if s.ReconcileAtStart {
		reconcile.FirstPassAtStart().Run(ctx, leases)
		return
	}
	reconcile.Run(ctx, leases)
}

func (s bootTestSettings) firstCIReconcileTick() duty.FirstTick {
	if s.CIReconcileAtStart {
		return duty.TickAtStart
	}
	return duty.TickAfterInterval
}

func (s bootTestSettings) runArchitectureImport(ctx context.Context, importer *architecture.Importer, leases duty.Leases, interval time.Duration) {
	if s.ArchitectureImportAtStart || interval > 0 {
		architecture.RunFromStart(ctx, importer, leases, interval)
		return
	}
	architecture.Run(ctx, importer, leases, interval)
}

func (s bootTestSettings) mergeBotIntervals() mergebot.Intervals {
	if s.MergeBotFast {
		return mergebot.FastIntervals()
	}
	return mergebot.Intervals{}
}

func (s bootTestSettings) searchFillTestHooks() textversions.TestHooks {
	return textversions.TestHooks{ShortHold: s.SearchFillShortHold}
}
