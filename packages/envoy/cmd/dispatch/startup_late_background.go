package main

import (
	"log/slog"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

func (state *startupState) startLateBackgroundLoops() {
	ctx, database, boot := state.ctx, state.database, state.boot
	background := state.background
	wakes, leases := state.wakes, state.leases
	eventsWake, checkStatesWake := wakes.events, wakes.checkStates
	maintenanceSweepLeases, checkStatesLeases := leases.maintenanceSweep, leases.checkStates
	if wakes.gitHubAuthority != nil {
		// Woken loop.
		go background.RunGitHubSnippetEvictions(ctx, wakes.gitHubAuthority)
	}
	// LEGION-550: resolves write_suggestions outcomes off the write path, from the events written
	// since its last pass, woken by every event commit whichever process made it. It reads the log
	// only up to the safe horizon of the API server's one events.Horizon, as the live event feed
	// does, since event ids are not commit order; it takes no lease: each of its pages holds the
	// suggestion_outcome_cursor row for update, which is what keeps two processes from judging one
	// page twice.
	// Woken loop.
	go api.RunSuggestionOutcomeSweep(ctx, database.Pool, background.EventHorizon(), eventsWake)
	// Woken loop.
	go background.RunCheckStates(ctx, checkStatesLeases, checkStatesWake)
	// The Idempotency-Keys past their 24 hours and the deliveries a process that died
	// left owed, once a minute across the processes under the suggestion-outcomes lease. It is a
	// timer and not a woken loop because no commit announces either, and it starts here because
	// it resumes those deliveries through the API server prepareServer builds (routes.New) just
	// before this stage.
	maintenanceInterval := api.MaintenanceSweepInterval
	if boot.MaintenanceSweepInterval > 0 {
		maintenanceInterval = boot.MaintenanceSweepInterval
	}
	// Timer that stays.
	maintenanceCtx := goingrun.WithRecordLogger(ctx, nil, processBuild())
	go api.RunMaintenanceSweep(maintenanceCtx, database.Pool, maintenanceInterval, maintenanceSweepLeases, background.ResumeDeliveries)
	// The ask's kept inbound count: each process counts again the asks a write marked, and fills
	// the asks with no count, at most half a connection's time (refs.KeptCounts), woken at each
	// commit that marked one. Every process runs it: a count from a snapshot older than another
	// process's count of the same ask is refused, so none leaves an older count standing.
	go (&refs.KeptCounts{Pool: database.Pool}).Run(ctx, wakes.keptCounts)
	// A step-on process starts them in serve, once its readiness gate has opened.
	if !boot.MigrateStep {
		state.startEventStoreMigrations()
	}
	// Shutdown joins the warm-up before closing the pool it reads.
	background.WarmCommentLists()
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
	// Boot pass with retries.
	go telemetry.Run(state.ctx, state.boot.ClickHouse, database.WithClickHouseMigrationKey, projectVisibilities(database.Pool), clock.Real(), telemetry.RetryInterval)
}
