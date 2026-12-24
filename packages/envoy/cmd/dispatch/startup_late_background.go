package main

import (
	"context"
	"log/slog"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/legionfacts"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

func (state *startupState) startLateBackgroundLoops() {
	ctx, database, boot := state.ctx, state.database, state.boot
	background := state.background
	wakes, leases := state.wakes, state.leases
	eventsWake, checkStatesWake := wakes.events, wakes.checkStates
	factsEventsWake, factsStateWake, factsChangesWake, factsWorkflow := wakes.factsEvents, wakes.factsState, wakes.factsChanges, wakes.factsWorkflow
	legionFactsLeases, maintenanceSweepLeases, checkStatesLeases := leases.legionFacts, leases.maintenanceSweep, leases.checkStates
	if wakes.gitHubAuthority != nil {
		go background.RunGitHubSnippetEvictions(ctx, wakes.gitHubAuthority)
	}
	go api.RunSuggestionOutcomeSweep(ctx, database.Pool, background.EventHorizon(), eventsWake)
	go background.RunCheckStates(ctx, checkStatesLeases, checkStatesWake)
	go legionfacts.Run(ctx, legionfacts.Deps{
		Pool:         database.Pool,
		Build:        processBuild(),
		Horizon:      background.EventHorizon(),
		Leases:       legionFactsLeases,
		Events:       factsEventsWake,
		Observations: factsStateWake,
		Deliveries:   factsChangesWake,
		Workflow:     factsWorkflow,
	})
	maintenanceInterval := api.MaintenanceSweepInterval
	if boot.MaintenanceSweepInterval > 0 {
		maintenanceInterval = boot.MaintenanceSweepInterval
	}
	maintenanceCtx := goingrun.WithRecordLogger(ctx, nil, processBuild())
	go api.RunMaintenanceSweep(maintenanceCtx, database.Pool, maintenanceInterval, maintenanceSweepLeases, background.SettleDeliveries, state.membershipPass())
	go (&refs.KeptCounts{Pool: database.Pool}).Run(ctx, wakes.keptCounts)
	if !boot.MigrateStep {
		state.startEventStoreMigrations()
	}
	background.WarmCommentLists()
}

func (state *startupState) membershipPass() func(context.Context) {
	cookie, ok := state.requestIdentity.(identity.CookieIdentity)
	if !ok || cookie.Membership == nil || !cookie.Membership.Holds() {
		return nil
	}
	deps := state.appCtx.APIDeps()
	pass := identity.MembershipPass{People: state.people, Membership: cookie.Membership, Outliving: api.PassOutlivingAsk(&deps)}
	return func(ctx context.Context) { pass.Run(ctx) }
}

func (state *startupState) startEventStoreMigrations() {
	if !state.boot.ClickHouse.Enabled() {
		return
	}
	database := state.database
	slog.Info("dispatch: starting the event store migrations")
	go telemetry.Run(state.ctx, state.boot.ClickHouse, database.WithClickHouseMigrationKey, projectVisibilities(database.Pool), clock.Real(), telemetry.RetryInterval)
}
