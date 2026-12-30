//go:build !testhooks

package main

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/architecture"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
)

func (bootTestSettings) skipsEmbedder() bool { return false }

func (bootTestSettings) poolOptions() []store.OpenOption { return nil }

func (bootTestSettings) afterPoolOpen(*store.Pool) {}

func (bootTestSettings) migrateWaitContext(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, timeout)
}

func (bootTestSettings) afterMigrateWaitPass(context.CancelFunc) {}

func (bootTestSettings) forcesSearchIndexBackground() bool { return false }

func (bootTestSettings) skipsOwedIndexBuild() bool { return false }

func (bootTestSettings) runDeliveryReconcile(ctx context.Context, reconcile *delivery.Reconcile, leases duty.Leases) {
	reconcile.Run(ctx, leases)
}

func (bootTestSettings) firstCIReconcileTick() duty.FirstTick { return duty.TickAfterInterval }

func (bootTestSettings) runArchitectureImport(ctx context.Context, importer *architecture.Importer, leases duty.Leases, interval time.Duration) {
	architecture.Run(ctx, importer, leases, interval)
}

func (bootTestSettings) mergeBotIntervals() mergebot.Intervals { return mergebot.Intervals{} }

func (bootTestSettings) searchFillTestHooks() textversions.TestHooks { return textversions.TestHooks{} }
