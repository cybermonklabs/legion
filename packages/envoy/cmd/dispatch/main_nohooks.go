//go:build !testhooks

package main

import (
	"context"
	"net/http"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/agentstream"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/modelpace"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/processes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
)

func testHookAgentStream() agentstream.Source { return nil }

func testHookAgentPublisher() core.AgentPublisher { return nil }

func applyStagedSetting(bootConfig) {}

func applyCoverageSettings(bootConfig) {}

func openAPIAtBoot(bootConfig) bool { return true }

func documentTestHooks(bootConfig, *docs.Deps) {}

func applyRoomSettings(bootConfig, *docs.Service) error { return nil }

func appTestHooks(bootConfig, *routes.AppContextOptions) {}

func processIDTestHook(*startupState, *routes.AppContextOptions) {}

func registrationTestHooks(registration *processes.Registration, err error) (*processes.Registration, error) {
	return registration, err
}

func testHookModels(*routes.AppContextOptions, writingSettings, *modelpace.Pacer, func()) {}

func recordRequestStarts(handler http.Handler) http.Handler { return handler }

func repairTestHooks(*core.Deps) {}

func logOutsideTurns() {}

func applyMigrateRetryBudget(*store.Store, bootConfig) {}

func testHookIntakeOptions(bootConfig, testHolds) []delivery.IntakeOption { return nil }

func reserveExtraLeaseCaller(bootConfig, *store.LeaseCallers) {}

func oidcGiveUp(bootConfig) []oidc.LazyOption { return nil }

func oidcGiveUpClock(bootConfig) clock.Timeouts { return nil }

func brokerTokenGiveUpArm(bootConfig) func(context.Context, time.Duration) (context.Context, context.CancelFunc) {
	return nil
}

type blockIndexTestWake struct{}

func blockIndexTestWakeOf(bootConfig, func(jobID, string) <-chan struct{}) blockIndexTestWake {
	return blockIndexTestWake{}
}

func (blockIndexTestWake) run(context.Context, *docs.Service, duty.Leases) bool { return false }
