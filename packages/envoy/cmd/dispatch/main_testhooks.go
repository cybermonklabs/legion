//go:build testhooks

package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/oidc"
)

var testHooksOff bool

func testHookAgentStream() agentstream.Source {
	if testHooksOff {
		return nil
	}
	slog.Info("dispatch: agent conversation relay served from the test hook")
	return agentstream.NewMemory()
}

func testHookAgentPublisher() core.AgentPublisher {
	if testHooksOff {
		return nil
	}
	slog.Info("dispatch: targeted messages for a session no store holds go to the test hook's recorder")
	return conversations.NewAgentPublishRecorder()
}

const createStagedLine = "dispatch: this test process creates the elements its block schema stages for the next version"

func applyStagedSetting(boot bootConfig) {
	if boot.CreateStaged {
		pmdoc.CreateStagedForTest()
		slog.Warn(createStagedLine, "setting", "DISPATCH_TEST_CREATE_STAGED=1")
	}
}

func applyCoverageSettings(boot bootConfig) {
	if boot.CoverageStatementTimeout > 0 {
		embedqueue.ShortenCoverageBoundForTest(boot.CoverageStatementTimeout)
	}
}

func openAPIAtBoot(boot bootConfig) bool {
	return !boot.OpenAPIOnFirstRequest
}

func documentTestHooks(boot bootConfig, built *docs.Deps) {
	if testHooksOff {
		return
	}
	built.TestHooks = true
	built.SafeDeleteHooks = boot.SafeDeleteHooks
	built.RoomFaults = boot.RoomFaults
}

// documentServiceForTest, where a test file of this package sets it in the test binary that serves
// as the Dispatch server, is handed the server's document service once it is built (the memory
// tests close the unused document rooms with it instead of waiting out their idle minute). It is
// handed over with the test hooks off as well, as the memory tests' servers run.
var documentServiceForTest func(*docs.Service)

func applyRoomSettings(boot bootConfig, documents *docs.Service) error {
	if documentServiceForTest != nil {
		documentServiceForTest(documents)
	}
	if testHooksOff || boot.RoomOutageRenewalPeriod == 0 {
		return nil
	}
	return documents.SetAwarenessOutageRenewalForTest(boot.RoomOutageRenewalPeriod)
}

func appTestHooks(boot bootConfig, built *routes.AppContextOptions) {
	built.TestHooks.ListenerRosterUncached = boot.ListenerRosterUncached
	if testHooksOff {
		return
	}
	built.TestHooks.Enabled = true
	built.TestHooks.SafeDelete = boot.SafeDeleteHooks
	built.TestHooks.FrozenSearch = boot.GoingFrozenSearch
	built.TestHooks.BeforeDeliveryCommit = beforeDeliveryCommit(boot.DeliveryCommit)
	if boot.ClockOffset != 0 {
		built.Clock = clock.Offset(clock.Real(), boot.ClockOffset)
		slog.Warn("dispatch: this test process's clock reads the real time moved by its offset", "setting", clockOffsetSetting,
			"offset", boot.ClockOffset.String(), "now", built.Clock.Now().UTC().Format(time.RFC3339))
	}
}

// testHookAgentClock is the command bar agent's clock under DISPATCH_TEST_CLOCK_OFFSET, the real
// clock moved by the offset its server was started with, or nil for the real clock where none is
// set.
func testHookAgentClock(env settingValues) clock.Clock {
	var by time.Duration
	if err := testHookClockOffset(env, &by); err != nil || by == 0 {
		return nil
	}
	return clock.Offset(clock.Real(), by)
}

// processIDTestHook gives the forget hook this process's serving registration ID, by which each
// process acknowledges a forget call.
func processIDTestHook(startup *startupState, built *routes.AppContextOptions) {
	if testHooksOff {
		return
	}
	built.TestHooks.ProcessID = func() string {
		if registration := startup.registered.Load(); registration != nil {
			return registration.ID
		}
		return ""
	}
}

// registrationTestHooks makes the registration notify the test hooks' fanout at its
// deregistration. Only the test hooks listen there, so a process without them sends nothing.
func registrationTestHooks(registration *processes.Registration, err error) (*processes.Registration, error) {
	if err == nil && !testHooksOff {
		registration.AnnounceDeregistration()
	}
	return registration, err
}

const deliveryHoldMessage = "test hold: delivery write held before commit"

func beforeDeliveryCommit(mode string) func(context.Context, string, string) error {
	switch mode {
	case deliveryCommitHold:
		return func(ctx context.Context, postKind, postID string) error {
			slog.Info(deliveryHoldMessage, "post_kind", postKind, "post_id", postID)
			<-ctx.Done()
			return ctx.Err()
		}
	case deliveryCommitRollback:
		return func(_ context.Context, postKind, postID string) error {
			return fmt.Errorf("DISPATCH_TEST_DELIVERY_COMMIT=%s: the %s write of %s rolls back",
				deliveryCommitRollback, postKind, postID)
		}
	default:
		return nil
	}
}

func recordRequestStarts(handler http.Handler) http.Handler {
	if testHooksOff {
		return handler
	}
	return accesslog.RecordRequestStart(handler)
}

func repairTestHooks(deps *core.Deps) {
	if testHooksOff {
		return
	}
	deps.TestHooks.Enabled = true
}

const (
	outsideTurnLine  = "dispatch: a transaction waited for an owner's lock outside its turn"
	outsideFenceLine = "dispatch: a transaction of a repeatable step committed outside the step's fence"
)

func logOutsideTurns() {
	if testHooksOff {
		return
	}
	var logged sync.Map
	store.WatchOwnerLocksForTest(func(seen store.TurnSighting) {
		line := outsideTurnLine
		switch {
		case seen.InTurn:
			return
		case seen.Unchecked:
			line = outsideFenceLine
		}
		if _, known := logged.LoadOrStore([2]string{line, seen.Opener}, true); !known {
			slog.Info(line, "opener", seen.Opener, "what", seen.What)
		}
	})
}

func applyMigrateRetryBudget(database *store.Store, boot bootConfig) {
	if boot.MigrateTestRetryBudget != 0 {
		database.SetLockingRetryBudgetForTest(boot.MigrateTestRetryBudget)
	}
}

func testHookIntakeOptions(boot bootConfig, holds testHolds) []delivery.IntakeOption {
	return append(boot.takeOptions(),
		delivery.WithShortTestHolds(boot.DeliveryShortHolds),
		delivery.WithIntakeLimits(holds.limits),
		delivery.WithTestStandbyReports(boot.DeliveryStandbyReports),
	)
}

func reserveExtraLeaseCaller(boot bootConfig, leaseCallers *store.LeaseCallers) {
	if boot.ExtraLeaseCaller == "" {
		return
	}
	if _, err := leaseCallers.For(boot.ExtraLeaseCaller); err != nil {
		slog.Error("dispatch: reserve the extra test lease caller", "error", err)
		os.Exit(1)
	}
}

func oidcGiveUp(boot bootConfig) []oidc.LazyOption {
	if boot.OIDCGiveUp.IsZero() {
		return nil
	}
	return []oidc.LazyOption{oidc.WithWaitArm(giveUpTimeouts{at: boot.OIDCGiveUp}.WithTimeout)}
}

func oidcGiveUpClock(boot bootConfig) clock.Timeouts {
	if boot.OIDCGiveUp.IsZero() {
		return nil
	}
	return giveUpTimeouts{at: boot.OIDCGiveUp}
}

// brokerTokenGiveUpArm ends both waits of the broker-token check, the broker's introspection and the
// spend of the token's DPoP proof, at DISPATCH_TEST_BROKER_TOKEN_GIVE_UP in place of their own
// bounds; unset, it is nil and each wait keeps its bound.
func brokerTokenGiveUpArm(boot bootConfig) func(context.Context, time.Duration) (context.Context, context.CancelFunc) {
	if boot.BrokerTokenGiveUp.IsZero() {
		return nil
	}
	return giveUpTimeouts{at: boot.BrokerTokenGiveUp}.WithTimeout
}

type giveUpTimeouts struct{ at clock.Deadline }

func (g giveUpTimeouts) WithTimeout(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc) {
	return g.at.WithTimeout(clock.Real(), ctx, bound)
}

const blockIndexTestWakeChannel = "dispatch_test_block_index"

type blockIndexTestWake struct{ wake <-chan struct{} }

func blockIndexTestWakeOf(boot bootConfig, wakeFor func(jobID, string) <-chan struct{}) blockIndexTestWake {
	if !boot.BlockIndexTestWake {
		return blockIndexTestWake{}
	}
	return blockIndexTestWake{wake: wakeFor(jobBlockIndexReconciliation, blockIndexTestWakeChannel)}
}

func (w blockIndexTestWake) run(ctx context.Context, documents *docs.Service, leases duty.Leases) bool {
	if w.wake == nil {
		return false
	}
	documents.RunBlockIndexReconciliationOnWake(ctx, leases, w.wake)
	return true
}
