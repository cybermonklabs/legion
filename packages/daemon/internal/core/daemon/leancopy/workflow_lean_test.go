//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

var workflowProofs = leanlink.NewTheorems("../../lean", "Cores.Daemon.WorkflowProofs",
	"Daemon.workflow_obligation_created", "Daemon.workflow_obligation_kept", "Daemon.workflow_owner_told_at_check",
	"Daemon.workflow_outage_item_holds", "Daemon.workflow_keeps_inv", "Daemon.workflow_obligation_created_coverage",
	"Daemon.workflow_obligation_kept_coverage", "Daemon.workflow_owner_told_at_check_coverage",
	"Daemon.workflow_outage_item_holds_coverage", "Daemon.workflow_opens_no_notice",
	"Daemon.workflow_opens_no_notice_coverage", "Daemon.workflow_no_notice_end",
	"Daemon.workflow_alerted", "Daemon.workflow_forwards",
	"Daemon.workflow_obligation_created_points_coverage", "Daemon.workflow_alerted_coverage",
	"Daemon.workflow_outage_item_holds_effects_coverage", "Daemon.workflow_forwards_coverage",
	"Daemon.workflow_obligation_kept_untaken_coverage",
)

func TestLean_workflow_obligation_created(t *testing.T) {
	workflowProofs.Check(t, "Daemon.workflow_obligation_created")
}

func TestLean_workflow_obligation_kept(t *testing.T) {
	workflowProofs.Check(t, "Daemon.workflow_obligation_kept")
}

func TestLean_workflow_owner_told_at_check(t *testing.T) {
	workflowProofs.Check(t, "Daemon.workflow_owner_told_at_check")
}

func TestLean_workflow_outage_item_holds(t *testing.T) {
	workflowProofs.Check(t, "Daemon.workflow_outage_item_holds")
}

func TestLean_workflow_keeps_inv(t *testing.T) {
	workflowProofs.Check(t, "Daemon.workflow_keeps_inv")
}

func TestLean_workflow_obligation_created_coverage(t *testing.T) {
	workflowProofs.Check(t, "Daemon.workflow_obligation_created_coverage")
}

func TestLean_workflow_obligation_kept_coverage(t *testing.T) {
	workflowProofs.Check(t, "Daemon.workflow_obligation_kept_coverage")
}

func TestLean_workflow_owner_told_at_check_coverage(t *testing.T) {
	workflowProofs.Check(t, "Daemon.workflow_owner_told_at_check_coverage")
}

func TestLean_workflow_outage_item_holds_coverage(t *testing.T) {
	workflowProofs.Check(t, "Daemon.workflow_outage_item_holds_coverage")
}

func TestLean_workflow_opens_no_notice(t *testing.T) {
	workflowProofs.Check(t, "Daemon.workflow_opens_no_notice")
}

func TestLean_workflow_opens_no_notice_coverage(t *testing.T) {
	workflowProofs.Check(t, "Daemon.workflow_opens_no_notice_coverage")
}

func TestLean_workflow_no_notice_end(t *testing.T) {
	workflowProofs.Check(t, "Daemon.workflow_no_notice_end")
}

func TestLean_workflow_alerted(t *testing.T) {
	workflowProofs.Check(t, "Daemon.workflow_alerted")
}

func TestLean_workflow_forwards(t *testing.T) {
	workflowProofs.Check(t, "Daemon.workflow_forwards")
}

func TestLean_workflow_obligation_created_points_coverage(t *testing.T) {
	workflowProofs.Check(t, "Daemon.workflow_obligation_created_points_coverage")
}

func TestLean_workflow_alerted_coverage(t *testing.T) {
	workflowProofs.Check(t, "Daemon.workflow_alerted_coverage")
}

func TestLean_workflow_outage_item_holds_effects_coverage(t *testing.T) {
	workflowProofs.Check(t, "Daemon.workflow_outage_item_holds_effects_coverage")
}

func TestLean_workflow_forwards_coverage(t *testing.T) {
	workflowProofs.Check(t, "Daemon.workflow_forwards_coverage")
}

func TestLean_workflow_obligation_kept_untaken_coverage(t *testing.T) {
	workflowProofs.Check(t, "Daemon.workflow_obligation_kept_untaken_coverage")
}

var workflowRun = leanlink.NewTheorems("../../lean", "Cores.Daemon.WorkflowRun",
	"Daemon.workflow_deadline_met", "Daemon.WorkflowWitness.latest_delays_reach_outage_by_deadline",
	"Daemon.WorkflowWitness.past_allowance_breaks_deadline", "Daemon.workflow_deadline_met_int64",
	"Daemon.WorkflowWitness.wrapped_outage_ask_outside_bound",
)

func TestLean_workflow_deadline_met(t *testing.T) {
	workflowRun.Check(t, "Daemon.workflow_deadline_met")
}

func TestLean_latest_delays_reach_outage_by_deadline(t *testing.T) {
	workflowRun.Check(t, "Daemon.WorkflowWitness.latest_delays_reach_outage_by_deadline")
}

func TestLean_past_allowance_breaks_workflow_deadline(t *testing.T) {
	workflowRun.Check(t, "Daemon.WorkflowWitness.past_allowance_breaks_deadline")
}

func TestLean_workflow_deadline_met_int64(t *testing.T) {
	workflowRun.Check(t, "Daemon.workflow_deadline_met_int64")
}

func TestLean_wrapped_outage_ask_outside_bound(t *testing.T) {
	workflowRun.Check(t, "Daemon.WorkflowWitness.wrapped_outage_ask_outside_bound")
}

// routeFaults are the planted wrong routes of the acceptance review: each module refutes a routed
// statement by a concrete run, and its control shows the copy answers otherwise on that run.
var (
	routeOwnerOnly = leanlink.NewTheorems("../../lean", "Cores.Daemon.Faults.RouteOwnerOnly",
		"Daemon.Faults.RouteOwnerOnly.owner_only_breaks_workflow_obligation_created",
		"Daemon.Faults.RouteOwnerOnly.owner_only_control")
	routeShift = leanlink.NewTheorems("../../lean", "Cores.Daemon.Faults.RouteShift",
		"Daemon.Faults.RouteShift.shift_route_breaks_workflow_obligation_created",
		"Daemon.Faults.RouteShift.shift_route_control")
	routeForget = leanlink.NewTheorems("../../lean", "Cores.Daemon.Faults.RouteForget",
		"Daemon.Faults.RouteForget.forget_route_breaks_workflow_outage_item_holds",
		"Daemon.Faults.RouteForget.forget_route_breaks_workflow_obligation_kept",
		"Daemon.Faults.RouteForget.forget_route_control")
	routeCarryAny = leanlink.NewTheorems("../../lean", "Cores.Daemon.Faults.RouteCarryAny",
		"Daemon.Faults.RouteCarryAny.carry_any_breaks_workflow_obligation_kept",
		"Daemon.Faults.RouteCarryAny.carry_any_control")
	routeTellAnyway = leanlink.NewTheorems("../../lean", "Cores.Daemon.Faults.RouteTellAnyway",
		"Daemon.Faults.RouteTellAnyway.tell_anyway_breaks_workflow_owner_told_at_check",
		"Daemon.Faults.RouteTellAnyway.tell_anyway_control")
	routeLater = leanlink.NewTheorems("../../lean", "Cores.Daemon.Faults.RouteLater",
		"Daemon.Faults.RouteLater.later_route_breaks_workflow_deadline_met",
		"Daemon.Faults.RouteLater.later_route_breaks_workflow_obligation_created",
		"Daemon.Faults.RouteLater.later_route_control")
)

func TestLean_owner_only_breaks_workflow_obligation_created(t *testing.T) {
	routeOwnerOnly.Check(t, "Daemon.Faults.RouteOwnerOnly.owner_only_breaks_workflow_obligation_created")
}

func TestLean_owner_only_control(t *testing.T) {
	routeOwnerOnly.Check(t, "Daemon.Faults.RouteOwnerOnly.owner_only_control")
}

func TestLean_shift_route_breaks_workflow_obligation_created(t *testing.T) {
	routeShift.Check(t, "Daemon.Faults.RouteShift.shift_route_breaks_workflow_obligation_created")
}

func TestLean_shift_route_control(t *testing.T) {
	routeShift.Check(t, "Daemon.Faults.RouteShift.shift_route_control")
}

func TestLean_forget_route_breaks_workflow_outage_item_holds(t *testing.T) {
	routeForget.Check(t, "Daemon.Faults.RouteForget.forget_route_breaks_workflow_outage_item_holds")
}

func TestLean_forget_route_breaks_workflow_obligation_kept(t *testing.T) {
	routeForget.Check(t, "Daemon.Faults.RouteForget.forget_route_breaks_workflow_obligation_kept")
}

func TestLean_forget_route_control(t *testing.T) {
	routeForget.Check(t, "Daemon.Faults.RouteForget.forget_route_control")
}

func TestLean_carry_any_breaks_workflow_obligation_kept(t *testing.T) {
	routeCarryAny.Check(t, "Daemon.Faults.RouteCarryAny.carry_any_breaks_workflow_obligation_kept")
}

func TestLean_carry_any_control(t *testing.T) {
	routeCarryAny.Check(t, "Daemon.Faults.RouteCarryAny.carry_any_control")
}

func TestLean_tell_anyway_breaks_workflow_owner_told_at_check(t *testing.T) {
	routeTellAnyway.Check(t, "Daemon.Faults.RouteTellAnyway.tell_anyway_breaks_workflow_owner_told_at_check")
}

func TestLean_tell_anyway_control(t *testing.T) {
	routeTellAnyway.Check(t, "Daemon.Faults.RouteTellAnyway.tell_anyway_control")
}

func TestLean_later_route_breaks_workflow_deadline_met(t *testing.T) {
	routeLater.Check(t, "Daemon.Faults.RouteLater.later_route_breaks_workflow_deadline_met")
}

func TestLean_later_route_breaks_workflow_obligation_created(t *testing.T) {
	routeLater.Check(t, "Daemon.Faults.RouteLater.later_route_breaks_workflow_obligation_created")
}

func TestLean_later_route_control(t *testing.T) {
	routeLater.Check(t, "Daemon.Faults.RouteLater.later_route_control")
}

var (
	startBound   = fault("WorkflowStartBound", "start_bound_breaks_workflow_obligation_created")
	dropsOpen    = fault("WorkflowDropsOpen", "drops_open_breaks_workflow_obligation_created")
	mootPassed   = fault("WorkflowMootPassed", "moot_passed_breaks_workflow_obligation_kept")
	noOwnerCheck = fault("WorkflowNoOwnerCheck", "no_owner_check_breaks_workflow_owner_told_at_check")
	skipsOutage  = fault("WorkflowSkipsOutage", "skips_outage_breaks_workflow_outage_item_holds")
	openNotice   = leanlink.NewTheorems("../../lean", "Cores.Daemon.Faults.RouteOpenNotice",
		"Daemon.Faults.RouteOpenNotice.open_notice_breaks_workflow_opens_no_notice",
		"Daemon.Faults.RouteOpenNotice.open_notice_breaks_workflow_obligation_created",
		"Daemon.Faults.RouteOpenNotice.open_notice_control")
)

func TestLean_start_bound_breaks_workflow_obligation_created(t *testing.T) {
	startBound.Check(t, startBound.Names[0])
}

func TestLean_drops_open_breaks_workflow_obligation_created(t *testing.T) {
	dropsOpen.Check(t, dropsOpen.Names[0])
}

func TestLean_skips_outage_breaks_workflow_outage_item_holds(t *testing.T) {
	skipsOutage.Check(t, skipsOutage.Names[0])
}

func TestLean_moot_passed_breaks_workflow_obligation_kept(t *testing.T) {
	mootPassed.Check(t, mootPassed.Names[0])
}

func TestLean_no_owner_check_breaks_workflow_owner_told_at_check(t *testing.T) {
	noOwnerCheck.Check(t, noOwnerCheck.Names[0])
}

func TestLean_open_notice_breaks_workflow_opens_no_notice(t *testing.T) {
	openNotice.Check(t, "Daemon.Faults.RouteOpenNotice.open_notice_breaks_workflow_opens_no_notice")
}

func TestLean_open_notice_breaks_workflow_obligation_created(t *testing.T) {
	openNotice.Check(t, "Daemon.Faults.RouteOpenNotice.open_notice_breaks_workflow_obligation_created")
}

func TestLean_open_notice_control(t *testing.T) {
	openNotice.Check(t, "Daemon.Faults.RouteOpenNotice.open_notice_control")
}

// workflowRound is the round obligation of the composed route (LEGION 2026-12-19 07:21:25Z). Since c2101c3a the core
// opens it, closes it answered at the reviewer's next report and moots it; the route gives the table each of those.
var workflowRound = leanlink.NewTheorems("../../lean", "Cores.Daemon.WorkflowRound",
	"Daemon.workflow_round_opens", "Daemon.workflow_round_ends", "Daemon.workflow_round_report",
	"Daemon.workflow_round_github", "Daemon.workflow_round_settle", "Daemon.round_opens_entry",
	"Daemon.reviewer_gone_told", "Daemon.reviewer_answers_in_time", "Daemon.github_ends_by_moot",
	"Daemon.next_round_opens_before_outage_ends")

func TestLean_workflow_round_opens(t *testing.T) {
	workflowRound.Check(t, "Daemon.workflow_round_opens")
}

func TestLean_workflow_round_ends(t *testing.T) {
	workflowRound.Check(t, "Daemon.workflow_round_ends")
}

func TestLean_workflow_round_report(t *testing.T) {
	workflowRound.Check(t, "Daemon.workflow_round_report")
}

func TestLean_workflow_round_github(t *testing.T) {
	workflowRound.Check(t, "Daemon.workflow_round_github")
}

func TestLean_workflow_round_settle(t *testing.T) {
	workflowRound.Check(t, "Daemon.workflow_round_settle")
}

func TestLean_round_opens_entry(t *testing.T) {
	workflowRound.Check(t, "Daemon.round_opens_entry")
}

func TestLean_reviewer_gone_told(t *testing.T) {
	workflowRound.Check(t, "Daemon.reviewer_gone_told")
}

func TestLean_reviewer_answers_in_time(t *testing.T) {
	workflowRound.Check(t, "Daemon.reviewer_answers_in_time")
}

func TestLean_github_ends_by_moot(t *testing.T) {
	workflowRound.Check(t, "Daemon.github_ends_by_moot")
}

func TestLean_next_round_opens_before_outage_ends(t *testing.T) {
	workflowRound.Check(t, "Daemon.next_round_opens_before_outage_ends")
}

// routeRound are the planted routes of the round obligation: each drops one of the core's round Open, Close and
// Moot (workflow_round_test.go's wfRoundDropped at c2101c3a), and the route before c2101c3a closes a round from the
// issue states, not from the core's answer.
var routeRound = leanlink.NewTheorems("../../lean", "Cores.Daemon.Faults.RouteRound",
	"Daemon.Faults.RouteRound.drop_breaks_workflow_round_opens",
	"Daemon.Faults.RouteRound.drop_breaks_workflow_obligation_created",
	"Daemon.Faults.RouteRound.drop_control",
	"Daemon.Faults.RouteRound.keep_answered_breaks_workflow_round_ends",
	"Daemon.Faults.RouteRound.keep_answered_control",
	"Daemon.Faults.RouteRound.moot_passed_breaks_workflow_round_ends",
	"Daemon.Faults.RouteRound.moot_passed_control",
	"Daemon.Faults.RouteRound.old_breaks_workflow_obligation_kept",
	"Daemon.Faults.RouteRound.old_breaks_workflow_round_ends",
	"Daemon.Faults.RouteRound.old_control")

func TestLean_drop_round_breaks_workflow_round_opens(t *testing.T) {
	routeRound.Check(t, "Daemon.Faults.RouteRound.drop_breaks_workflow_round_opens")
}

func TestLean_drop_round_breaks_workflow_obligation_created(t *testing.T) {
	routeRound.Check(t, "Daemon.Faults.RouteRound.drop_breaks_workflow_obligation_created")
}

func TestLean_drop_round_control(t *testing.T) {
	routeRound.Check(t, "Daemon.Faults.RouteRound.drop_control")
}

func TestLean_keep_answered_breaks_workflow_round_ends(t *testing.T) {
	routeRound.Check(t, "Daemon.Faults.RouteRound.keep_answered_breaks_workflow_round_ends")
}

func TestLean_keep_answered_control(t *testing.T) {
	routeRound.Check(t, "Daemon.Faults.RouteRound.keep_answered_control")
}

func TestLean_round_moot_passed_breaks_workflow_round_ends(t *testing.T) {
	routeRound.Check(t, "Daemon.Faults.RouteRound.moot_passed_breaks_workflow_round_ends")
}

func TestLean_round_moot_passed_control(t *testing.T) {
	routeRound.Check(t, "Daemon.Faults.RouteRound.moot_passed_control")
}

func TestLean_old_round_close_breaks_workflow_obligation_kept(t *testing.T) {
	routeRound.Check(t, "Daemon.Faults.RouteRound.old_breaks_workflow_obligation_kept")
}

func TestLean_old_round_close_breaks_workflow_round_ends(t *testing.T) {
	routeRound.Check(t, "Daemon.Faults.RouteRound.old_breaks_workflow_round_ends")
}

func TestLean_old_round_close_control(t *testing.T) {
	routeRound.Check(t, "Daemon.Faults.RouteRound.old_control")
}
