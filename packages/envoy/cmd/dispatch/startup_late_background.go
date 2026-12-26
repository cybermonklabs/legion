package main

import (
	"github.com/sjawhar/envoy/internal/dispatch/activityoverview"
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/legionfacts"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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
	go api.RunMaintenanceSweep(maintenanceCtx, database.Pool, maintenanceInterval, maintenanceSweepLeases, background.SettleDeliveries)
	go (&refs.KeptCounts{Pool: database.Pool}).Run(ctx, wakes.keptCounts)
	state.startActivityOverview()
	if !boot.MigrateStep {
		state.startEventStoreMigrations()
	}
	background.WarmCommentLists()
}

// startActivityOverview keeps the Overview's derived issue rows from the issue changes, with a
// pass at boot: no request fills them and no timer rescans them.
func (state *startupState) startActivityOverview() {
	go activityoverview.Run(state.ctx, &activityoverview.Tables{Pool: state.database.Pool}, state.wakes.activityOverview)
}

func (state *startupState) startEventStoreMigrations() {
	if !state.boot.ClickHouse.Enabled() {
		return
	}
	slog.Info("dispatch: starting the event store migrations")
	go runEventStore(state.ctx, state.boot.ClickHouse, state.database, state.wakes.eventStore)
}
