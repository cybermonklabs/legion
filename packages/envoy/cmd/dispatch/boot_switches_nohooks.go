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

// invitedSignInAvailable holds invited Google sign-in back in the production build while restricted
// members are unavailable.
func (bootTestSettings) invitedSignInAvailable() bool { return false }

func (bootTestSettings) poolOptions() []store.OpenOption { return nil }

func (bootTestSettings) storeOptions() []store.OpenOption { return nil }

func (bootTestSettings) afterPoolOpen(*store.Pool) {}

func (bootTestSettings) migrateWaitLimit(timeout time.Duration) time.Duration { return timeout }

func (bootTestSettings) afterMigrateWaitPass(context.CancelFunc) {}

func (bootTestSettings) forcesSearchIndexBackground() bool { return false }

func (bootTestSettings) skipsOwedIndexBuild() bool { return false }

func (bootTestSettings) beforeDeliveryReconcile(context.Context, *delivery.Reconcile, duty.Leases) {}

func (bootTestSettings) firstCIReconcileTick(tick duty.FirstTick) duty.FirstTick { return tick }

func (bootTestSettings) beforeArchitectureImport(context.Context, *architecture.Importer, duty.Leases, time.Duration) {
}

func (bootTestSettings) mergeBotIntervals() mergebot.Intervals { return mergebot.Intervals{} }

func (bootTestSettings) searchFillTestHooks() textversions.TestHooks { return textversions.TestHooks{} }
