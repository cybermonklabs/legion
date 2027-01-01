package main

import (
	"cmp"
	"log/slog"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access/lossnotes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/usecases"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cipher"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingrun"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legionfacts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

func (state *startupState) startLateBackgroundLoops() {
	ctx, database, boot := state.ctx, state.database, state.boot
	background := state.background
	wakes, leases, runner := state.wakes, state.leases, &state.runner
	eventsWake, checkStatesWake := wakes.events, wakes.checkStates
	factsEventsWake, factsStateWake, factsChangesWake, factsWorkflow := wakes.factsEvents, wakes.factsState, wakes.factsChanges, wakes.factsWorkflow
	if wakes.gitHubAuthority != nil {
		runner.startJob(jobGitHubSnippetEvictions, func() { background.RunGitHubSnippetEvictions(ctx, wakes.gitHubAuthority) })
	}
	runner.startJob(jobSuggestionOutcomeSweep, func() {
		asks.RunSuggestionOutcomeSweep(ctx, database.Pool, background.EventHorizon(), eventsWake, boot.SuggestionOutcomePeriod)
	})
	runner.startJob(jobCheckStates, func() {
		background.RunCheckStates(ctx, leases.jobs[jobCheckStates], checkStatesWake)
	})
	runner.startJob(jobLegionFacts, func() {
		legionfacts.Run(ctx, legionfacts.Deps{
			Pool:         database.Pool,
			Changes:      background.DeliveryChanges,
			Build:        processBuild(),
			Horizon:      background.EventHorizon(),
			Leases:       leases.jobs[jobLegionFacts],
			LeaseRetry:   boot.LeaseInterval,
			Events:       factsEventsWake,
			Observations: factsStateWake,
			Deliveries:   factsChangesWake,
			Workflow:     factsWorkflow,
		})
	})
	runner.startJob(jobDeliveryChangesAge, func() { delivery.RunWaitingAge(ctx, database.Pool, state.met, clock.Real()) })
	maintenanceInterval := cmp.Or(boot.MaintenanceSweepInterval, usecases.MaintenanceSweepInterval)
	maintenanceCtx := goingrun.WithRecordLogger(ctx, nil, processBuild())
	runner.startJob(jobMaintenanceSweep, func() {
		usecases.RunMaintenanceSweep(maintenanceCtx, database.Pool, maintenanceInterval, leases.jobs[jobMaintenanceSweep])
	})
	runner.startJob(jobDeliveryResume, func() {
		conversations.RunDeliveryResume(ctx, maintenanceInterval, leases.jobs[jobDeliveryResume], background.SettleDeliveries)
	})
	runner.startJob(jobKeptCounts, func() {
		(&refs.KeptCounts{Pool: database.Pool}).Run(ctx, wakes.keptCounts)
	})
	runner.startJob(jobAccessLosses, func() {
		var broker lossnotes.Broker
		if boot.AgentSecretsURL != "" {
			broker = cipher.New(boot.AgentSecretsURL, boot.AgentSecretsTokenFile)
		}
		lossnotes.Run(ctx, database.Pool, broker, state.met)
	})
	if !boot.MigrateStep {
		state.startEventStoreMigrations()
	}
	if runner.recordJob(jobCommentListWarm) {
		background.WarmCommentLists()
	}
	if runner.recordJob(jobChangePlanner) {
		background.RunChangePlanner(ctx)
	}
	if runner.recordJob(jobHorizonObserver) {
		background.StartHorizonObserver()
	}
	if runner.recordJob(jobSocketAccessRefresh) {
		background.StartSocketAccessRefresh()
	}
}

func (state *startupState) startEventStoreMigrations() {
	if !state.boot.ClickHouse.Enabled() {
		return
	}
	if !state.runner.allows(jobEventStoreMigrations) {
		return
	}
	slog.Info("dispatch: starting the event store migrations")
	state.runner.startJob(jobEventStoreMigrations, func() { runEventStore(state.ctx, state.boot.ClickHouse, state.database, state.wakes.eventStore) })
}
