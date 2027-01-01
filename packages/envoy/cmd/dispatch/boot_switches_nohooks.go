//go:build !testhooks

package main

import (
	"context"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/architecture"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/textversions"
)

func (bootTestSettings) skipsEmbedder() bool { return false }

func (bootTestSettings) poolOptions() []store.OpenOption { return nil }

func (bootTestSettings) storeOptions() []store.OpenOption { return nil }

func (bootTestSettings) afterPoolOpen(*store.Pool) {}

func (bootTestSettings) migrateWaitLimit(timeout time.Duration) time.Duration { return timeout }

func (bootTestSettings) afterMigrateWaitPass(context.CancelFunc) {}

func (bootTestSettings) forcesSearchIndexBackground() bool { return false }

func (bootTestSettings) skipsOwedIndexBuild() bool { return false }

func (bootTestSettings) beforeDeliveryReconcile(context.Context, *delivery.Reconcile, duty.Leases) {}

func (bootTestSettings) takeOptions() []delivery.IntakeOption { return nil }

func (bootTestSettings) firstCIReconcileTick(tick duty.FirstTick) duty.FirstTick { return tick }

func (bootTestSettings) beforeArchitectureImport(context.Context, *architecture.Importer, duty.Leases, time.Duration) {
}

func (bootTestSettings) ciRepairWaits() cievents.Waits { return cievents.DefaultWaits }

func (bootTestSettings) mergeBotIntervals() mergebot.Intervals { return mergebot.Intervals{} }

func (bootTestSettings) searchFillTestHooks() textversions.TestHooks { return textversions.TestHooks{} }
