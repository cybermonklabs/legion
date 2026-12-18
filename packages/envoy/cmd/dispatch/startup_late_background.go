package main

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/legionfacts"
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
	// LEGION-550: resolves write_suggestions outcomes off the write path, from the events written
	// since its last pass, woken by every event commit whichever process made it. It reads the log
	// only up to the safe horizon of the API server's one events.Horizon, as the live event feed
	// does, since event ids are not commit order; it takes no lease: each of its pages holds the
	// suggestion_outcome_cursor row for update, which is what keeps two processes from judging one
	// page twice.
	go api.RunSuggestionOutcomeSweep(ctx, database.Pool, background.EventHorizon(), eventsWake)
	// Each change of the state of a `before_merge` check at an open pull request head, or at a
	// head an open pull request left, is stored by this process's settler, which appends no
	// check.state_changed for it in this release (api/check_states.go): the triggers of the tables
	// a state is computed from mark the issue owed and notify api.CheckStatesOwedChannel at the
	// writer's commit, and the settler stores the change under the issue's lease, with a pass at
	// start and one after each LISTEN of the hub for a mark no notification reached, and no
	// periodic pass. It reads CI from the listener's record alone, never from GitHub.
	go background.RunCheckStates(ctx, checkStatesLeases, checkStatesWake)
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
	// The Idempotency-Keys past their 24 hours, the deliveries a process that died left owed and,
	// under the Google rule, the membership pass, once a minute across the processes under the
	// suggestion-outcomes lease. It is a timer and not a woken loop because no commit announces
	// any of them, and it starts here because it resumes those deliveries through the API server
	// prepareServer builds (routes.New) just before this stage.
	maintenanceInterval := api.MaintenanceSweepInterval
	if boot.MaintenanceSweepInterval > 0 {
		maintenanceInterval = boot.MaintenanceSweepInterval
	}
	go api.RunMaintenanceSweep(ctx, database.Pool, maintenanceInterval, maintenanceSweepLeases, background.ResumeDeliveries, state.membershipPass())
	// Shutdown joins the warm-up before closing the pool it reads.
	background.WarmCommentLists()
}

// membershipPass is one run of the membership pass (identity.MembershipPass) over the process's
// people store, through the membership its requests confirm with and the question its sign-out
// asks (api.OutlivingAsk, on the API's own database and broker client); nil under every rule but
// the Google rule, which alone holds people and keeps refresh tokens for them.
func (state *startupState) membershipPass() func(context.Context) {
	cookie, ok := state.requestIdentity.(identity.CookieIdentity)
	if !ok || cookie.Membership == nil || !cookie.Membership.Holds() {
		return nil
	}
	deps := state.appCtx.APIDeps()
	pass := identity.MembershipPass{People: state.people, Membership: cookie.Membership, Outliving: api.OutlivingAsk(&deps)}
	return func(ctx context.Context) { pass.Run(ctx) }
}
