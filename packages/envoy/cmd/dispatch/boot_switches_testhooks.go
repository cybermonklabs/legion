//go:build testhooks

package main

import (
	"context"
	"log/slog"
	"os"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/architecture"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/textversions"
)

func (s bootTestSettings) skipsEmbedder() bool {
	if s.EmbedderOff {
		slog.Warn("dispatch: meaning search unavailable", "error", "DISPATCH_TEST_EMBEDDER_OFF=1")
	}
	return s.EmbedderOff
}

func (s bootTestSettings) poolOptions() []store.OpenOption {
	var options []store.OpenOption
	if s.ApplicationName != nil {
		options = append(options, store.WithApplicationName(*s.ApplicationName))
	}
	if s.PoolBudget > 0 {
		options = append(options, store.WithPoolBudget(s.PoolBudget))
	}
	if s.PoolIdle > 0 {
		options = append(options, store.WithMaxConnIdleTime(s.PoolIdle))
	}
	return options
}

func (s bootTestSettings) storeOptions() []store.OpenOption {
	var options []store.OpenOption
	if s.SmallIndexBuildBudget > 0 {
		options = append(options, store.WithIndexBuildBudget(s.SmallIndexBuildBudget))
	}
	if s.LargeTableBytes > 0 {
		options = append(options, store.WithLargeTableBytes(s.LargeTableBytes))
	}
	if s.ExtraMigrations != "" {
		options = append(options, store.WithExtraMigrations(os.DirFS(s.ExtraMigrations)))
	}
	if len(s.RetiredIndexes) > 0 {
		options = append(options, store.WithRetiredIndexes(s.RetiredIndexes...))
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

const migrateWaitOnceLimit = 24 * time.Hour

func (s bootTestSettings) migrateWaitLimit(timeout time.Duration) time.Duration {
	if s.MigrateWaitOnce {
		return migrateWaitOnceLimit
	}
	return timeout
}

func (s bootTestSettings) afterMigrateWaitPass(stop context.CancelFunc) {
	if s.MigrateWaitOnce {
		stop()
	}
}

func (s bootTestSettings) forcesSearchIndexBackground() bool { return s.SearchIndexBackground }

func (s bootTestSettings) skipsOwedIndexBuild() bool { return s.IndexBuildJobOff }

func (s bootTestSettings) beforeDeliveryReconcile(ctx context.Context, reconcile *delivery.Reconcile, leases duty.Leases) {
	reconcile.SetCIRepairLimit(s.CIRepairPassLimit)
	if s.ReconcileAtStart {
		reconcile.RunFirstPass(ctx, leases)
	}
}

func (s bootTestSettings) takeOptions() []delivery.IntakeOption {
	return []delivery.IntakeOption{delivery.WithTakeDeadline(s.IntakeTakeDeadline)}
}

func (s bootTestSettings) firstCIReconcileTick(tick duty.FirstTick) duty.FirstTick {
	if s.CIReconcileAtStart {
		return duty.TickAtStart
	}
	return tick
}

func (s bootTestSettings) beforeArchitectureImport(ctx context.Context, importer *architecture.Importer, leases duty.Leases, interval time.Duration) {
	if s.ArchitectureImportAtStart || interval > 0 {
		architecture.RunFirstPass(ctx, importer, leases, interval)
	}
}

func (s bootTestSettings) ciRepairWaits() cievents.Waits {
	waits := cievents.DefaultWaits
	if after := s.CIOverdueAfter; after > 0 {
		waits.W, waits.G, waits.GJob = min(waits.W, after), min(waits.G, after), min(waits.GJob, after)
	}
	return waits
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
