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
	// The ask's kept inbound count: each process counts again the asks a write marked, and fills
	// the asks with no count, at most half a connection's time (refs.KeptCounts), woken at each
	// commit that marked one. Every process runs it: a count from a snapshot older than another
	// process's count of the same ask is refused, so none leaves an older count standing.
	go (&refs.KeptCounts{Pool: database.Pool}).Run(ctx, wakes.keptCounts)
	if !boot.MigrateStep {
		state.startEventStoreMigrations()
	}
	background.WarmCommentLists()
}

// membershipPass is one run of the membership pass (identity.MembershipPass) over the process's
// people store, through the membership its requests confirm with and the access
// question sign-out also asks, bounded for the pass (api.PassOutlivingAsk); nil under every rule but
// the Google rule, which alone holds people and keeps refresh tokens for them.
func (state *startupState) membershipPass() func(context.Context) {
	cookie, ok := state.requestIdentity.(identity.CookieIdentity)
	if !ok || cookie.Membership == nil || !cookie.Membership.Holds() {
		return nil
	}
	deps := state.appCtx.APIDeps()
	pass := identity.MembershipPass{People: state.people, Membership: cookie.Membership, Outliving: api.PassOutlivingAsk(&deps)}
	return func(ctx context.Context) { pass.Run(ctx) }
}

// startEventStoreMigrations starts the event store's ClickHouse migrations, where the deployment
// configures ClickHouse: in the background and on a key of their own
// (store.WithClickHouseMigrationKey), so a ClickHouse that is down or refuses a statement holds
// neither the boot, nor the Postgres migrations, nor readiness, and a failed run is tried again
// every telemetry.RetryInterval while everything else serves. Once they apply, each project's
// visibility as of this boot (projectVisibilities) is stored beside them, so the store's views read
// every project, not only those a change has named since the store began reading the bus.
// `envoy-dispatch migrate` does not run them, so a ClickHouse outage never fails the migrate Job.
func (state *startupState) startEventStoreMigrations() {
	if !state.boot.ClickHouse.Enabled() {
		return
	}
	database := state.database
	slog.Info("dispatch: starting the event store migrations")
	go telemetry.Run(state.ctx, state.boot.ClickHouse, database.WithClickHouseMigrationKey, projectVisibilities(database.Pool), clock.Real(), telemetry.RetryInterval)
}
