package main

import (
	"cmp"
	"context"
	"log/slog"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/access/lossnotes"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/legionfacts"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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
		api.RunSuggestionOutcomeSweep(ctx, database.Pool, background.EventHorizon(), eventsWake, boot.SuggestionOutcomePeriod)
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
	maintenanceInterval := cmp.Or(boot.MaintenanceSweepInterval, api.MaintenanceSweepInterval)
	maintenanceCtx := goingrun.WithRecordLogger(ctx, nil, processBuild())
	runner.startJob(jobMaintenanceSweep, func() {
		api.RunMaintenanceSweep(maintenanceCtx, database.Pool, maintenanceInterval, leases.jobs[jobMaintenanceSweep])
	})
	runner.startJob(jobDeliveryResume, func() {
		conversations.RunDeliveryResume(ctx, maintenanceInterval, leases.jobs[jobDeliveryResume], func(ctx context.Context) error {
			if state.passkeys != nil {
				if err := state.passkeys.SweepUninvited(ctx); err != nil {
					slog.Warn("dispatch: passkey access recheck failed", "error", err)
				}
			}
			return background.SettleDeliveries(ctx)
		})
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
