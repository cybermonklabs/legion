package main

import (
	"cmp"
	"log/slog"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/access/lossnotes"
	"github.com/sjawhar/envoy/internal/dispatch/api/asks"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"

	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func (state *startupState) startLateBackgroundLoops() {
	ctx, database, boot := state.ctx, state.database, state.boot
	background := state.background
	wakes, leases, runner := state.wakes, state.leases, &state.runner
	eventsWake, checkStatesWake := wakes.events, wakes.checkStates
	bodies := &state.nonGitHubBodies
	if wakes.gitHubAuthority != nil {
		runner.startJobOn(bodies, jobGitHubSnippetEvictions, func() { background.RunGitHubSnippetEvictions(ctx, wakes.gitHubAuthority) })
	}
	runner.startJobOn(bodies, jobSuggestionOutcomeSweep, func() {
		asks.RunSuggestionOutcomeSweep(ctx, database.Pool, background.EventHorizon(), eventsWake, boot.SuggestionOutcomePeriod)
	})
	runner.startJobOn(&state.publisherProducers, jobCheckStates, func() {
		background.RunCheckStates(ctx, leases.jobs[jobCheckStates], checkStatesWake)
	})
	runner.startJobOn(bodies, jobDeliveryChangesAge, func() { delivery.RunWaitingAge(ctx, database.Pool, state.met, clock.Real()) })
	maintenanceInterval := cmp.Or(boot.MaintenanceSweepInterval, usecases.MaintenanceSweepInterval)
	maintenanceCtx := goingrun.WithRecordLogger(ctx, nil, processBuild())
	runner.startJobOn(bodies, jobMaintenanceSweep, func() {
		usecases.RunMaintenanceSweep(maintenanceCtx, database.Pool, maintenanceInterval, leases.jobs[jobMaintenanceSweep])
	})
	resumeStopped := runner.startTrackedJob(jobDeliveryResume, func() {
		conversations.RunDeliveryResume(ctx, maintenanceInterval, leases.jobs[jobDeliveryResume], background.SettleDeliveries)
	})
	state.waitMaintenance = func() { waitForJob(resumeStopped) }
	runner.startJobOn(bodies, jobKeptCounts, func() {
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
	state.runner.startJobOn(&state.nonGitHubBodies, jobEventStoreMigrations, func() { runEventStore(state.ctx, state.boot.ClickHouse, state.database, state.wakes.eventStore) })
}
