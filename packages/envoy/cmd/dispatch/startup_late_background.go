package main

import (
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/legionfacts"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

func (state *startupState) startLateBackgroundLoops() {
	ctx, database, boot := state.ctx, state.database, state.boot
	background := state.background
	wakes, leases, runner := state.wakes, state.leases, &state.runner
	eventsWake, checkStatesWake := wakes.events, wakes.checkStates
	factsEventsWake, factsStateWake, factsChangesWake, factsWorkflow := wakes.factsEvents, wakes.factsState, wakes.factsChanges, wakes.factsWorkflow
	if wakes.gitHubAuthority != nil {
		// Woken loop.
		runner.startJob(jobGitHubSnippetEvictions, func() { background.RunGitHubSnippetEvictions(ctx, wakes.gitHubAuthority) })
	}
	// LEGION-550: resolves write_suggestions outcomes off the write path, from the events written
	// since its last pass, woken by every event commit whichever process made it. It reads the log
	// only up to the safe horizon of the API server's one events.Horizon, as the live event feed
	// does, since event ids are not commit order; it takes no lease: each of its pages holds the
	// suggestion_outcome_cursor row for update, which is what keeps two processes from judging one
	// page twice.
	// Woken loop.
	runner.startJob(jobSuggestionOutcomeSweep, func() {
		api.RunSuggestionOutcomeSweep(ctx, database.Pool, background.EventHorizon(), eventsWake)
	})
	// Woken loop.
	runner.startJob(jobCheckStates, func() {
		background.RunCheckStates(ctx, leases.jobs[jobCheckStates], checkStatesWake)
	})
	// dispatch://INFRA-2915: the per-issue Legion facts, computed once and stored as rows of
	// issue_facts, so the board reads rows and computes nothing but the close of each open part
	// at its own clock. The consumer recomputes an issue when one of its five inputs moves - the
	// issue's events, the daemon's observations, a pull request's merge time, the issue's plans
	// and its runs - and at no other time: a row holds its facts closed at the newest input they
	// read and how fast each grows after it, so no timer rewrites a row (legionfacts.Run). It takes
	// the legion-facts lease: a pass reads its cursors, computes the rows and writes both in one
	// transaction, so two processes woken by one commit must not run a pass at once. It reads the
	// event log up to the safe horizon of the same events.Horizon the suggestion sweep above
	// reads, for the same reason.
	// Woken loop.
	runner.startJob(jobLegionFacts, func() {
		legionfacts.Run(ctx, legionfacts.Deps{
			Pool:         database.Pool,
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
	// Both timers tick at the same interval, but neither waits for the other's lease.
	maintenanceInterval := api.MaintenanceSweepInterval
	if boot.MaintenanceSweepInterval > 0 {
		maintenanceInterval = boot.MaintenanceSweepInterval
	}
	// Timer that stays.
	runner.startJob(jobMaintenanceSweep, func() {
		api.RunMaintenanceSweep(ctx, database.Pool, maintenanceInterval, leases.jobs[jobMaintenanceSweep])
	})
	// Timer that stays.
	runner.startJob(jobDeliveryResume, func() {
		api.RunDeliveryResume(ctx, maintenanceInterval, leases.jobs[jobDeliveryResume], background.ResumeDeliveries)
	})
	// The ask's kept inbound count: each process counts again the asks a write marked, and fills
	// the asks with no count, at most half a connection's time (refs.KeptCounts), woken at each
	// commit that marked one. Every process runs it: a count from a snapshot older than another
	// process's count of the same ask is refused, so none leaves an older count standing.
	go (&refs.KeptCounts{Pool: database.Pool}).Run(ctx, wakes.keptCounts)
	// The event store's ClickHouse migrations, where the deployment configures ClickHouse: in the
	// background and on a key of their own (store.WithClickHouseMigrationKey), so a ClickHouse
	// that is down or refuses a statement holds neither the boot nor the Postgres migrations, and
	// a failed run is tried again every telemetry.RetryInterval while everything else serves.
	// Once they apply, each project's visibility as of this boot (projectVisibilities) is stored
	// beside them, so the store's views read every project, not only those a change has named
	// since the store began reading the bus.
	if boot.ClickHouse.Enabled() {
		// Boot pass with retries.
		runner.startJob(jobEventStoreMigrations, func() {
			telemetry.Run(ctx, boot.ClickHouse, database.WithClickHouseMigrationKey, projectVisibilities(database.Pool), clock.Real(), telemetry.RetryInterval)
		})
	}
	// WarmCommentLists starts its own goroutine; shutdown joins the warm-up before closing the
	// pool it reads.
	if runner.recordJob(jobCommentListWarm) {
		background.WarmCommentLists()
	}
}
