//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

// The reads, joins and rounds the workflow core asks, each an obligation the route opens
// (LEGION 2026-12-17 22:45Z part (c), and 23:07Z for the round).
var (
	workflowAskedClosed = leanlink.NewTheorems("../../lean", "Cores.Daemon.WorkflowProofs",
		"Daemon.workflow_asked_closed")
	workflowReadJoinDeadline = leanlink.NewTheorems("../../lean", "Cores.Daemon.WorkflowRun",
		"Daemon.workflow_read_join_deadline_met")
	workflowAsked = leanlink.NewTheorems("../../lean", "Cores.Daemon.WorkflowAsked",
		"Daemon.WorkflowWitness.read_opened_routed", "Daemon.WorkflowWitness.read_answered_at_work_point",
		"Daemon.WorkflowWitness.read_answered_after_step", "Daemon.WorkflowWitness.read_unanswered_reaches_outage",
		"Daemon.WorkflowWitness.join_opened_routed", "Daemon.WorkflowWitness.join_made_at_work_point",
		"Daemon.WorkflowWitness.join_made_after_step", "Daemon.WorkflowWitness.join_unmade_reaches_outage",
		"Daemon.WorkflowWitness.round_opened_routed", "Daemon.WorkflowWitness.rounds_ended_after_step",
		"Daemon.WorkflowWitness.round_unanswered_reaches_outage", "Daemon.WorkflowWitness.round_reasked_after_answer",
		"Daemon.WorkflowWitness.round_opened_by_core", "Daemon.WorkflowWitness.round_reasked_by_core",
		"Daemon.WorkflowWitness.round_replay_keeps_round")
	routeNoReadObligation = leanlink.NewTheorems("../../lean", "Cores.Daemon.Faults.RouteNoReadObligation",
		"Daemon.Faults.RouteNoReadObligation.no_read_obligation_breaks_workflow_read_join_deadline_met",
		"Daemon.Faults.RouteNoReadObligation.no_read_obligation_control")
	routeAskedAtWorkPointOnly = leanlink.NewTheorems("../../lean", "Cores.Daemon.Faults.RouteAskedAtWorkPointOnly",
		"Daemon.Faults.RouteAskedAtWorkPointOnly.at_work_point_only_breaks_workflow_asked_closed",
		"Daemon.Faults.RouteAskedAtWorkPointOnly.at_work_point_only_control")
)

func TestLean_workflow_asked_closed(t *testing.T) {
	workflowAskedClosed.Check(t, "Daemon.workflow_asked_closed")
}

func TestLean_workflow_read_join_deadline_met(t *testing.T) {
	workflowReadJoinDeadline.Check(t, "Daemon.workflow_read_join_deadline_met")
}

func TestLean_read_opened_routed(t *testing.T) {
	workflowAsked.Check(t, "Daemon.WorkflowWitness.read_opened_routed")
}

func TestLean_read_answered_at_work_point(t *testing.T) {
	workflowAsked.Check(t, "Daemon.WorkflowWitness.read_answered_at_work_point")
}

func TestLean_read_answered_after_step(t *testing.T) {
	workflowAsked.Check(t, "Daemon.WorkflowWitness.read_answered_after_step")
}

func TestLean_read_unanswered_reaches_outage(t *testing.T) {
	workflowAsked.Check(t, "Daemon.WorkflowWitness.read_unanswered_reaches_outage")
}

func TestLean_join_opened_routed(t *testing.T) {
	workflowAsked.Check(t, "Daemon.WorkflowWitness.join_opened_routed")
}

func TestLean_join_made_at_work_point(t *testing.T) {
	workflowAsked.Check(t, "Daemon.WorkflowWitness.join_made_at_work_point")
}

func TestLean_join_made_after_step(t *testing.T) {
	workflowAsked.Check(t, "Daemon.WorkflowWitness.join_made_after_step")
}

func TestLean_join_unmade_reaches_outage(t *testing.T) {
	workflowAsked.Check(t, "Daemon.WorkflowWitness.join_unmade_reaches_outage")
}

func TestLean_round_opened_routed(t *testing.T) {
	workflowAsked.Check(t, "Daemon.WorkflowWitness.round_opened_routed")
}

func TestLean_rounds_ended_after_step(t *testing.T) {
	workflowAsked.Check(t, "Daemon.WorkflowWitness.rounds_ended_after_step")
}

func TestLean_round_unanswered_reaches_outage(t *testing.T) {
	workflowAsked.Check(t, "Daemon.WorkflowWitness.round_unanswered_reaches_outage")
}

func TestLean_round_reasked_after_answer(t *testing.T) {
	workflowAsked.Check(t, "Daemon.WorkflowWitness.round_reasked_after_answer")
}

func TestLean_round_opened_by_core(t *testing.T) {
	workflowAsked.Check(t, "Daemon.WorkflowWitness.round_opened_by_core")
}

func TestLean_round_reasked_by_core(t *testing.T) {
	workflowAsked.Check(t, "Daemon.WorkflowWitness.round_reasked_by_core")
}

func TestLean_round_replay_keeps_round(t *testing.T) {
	workflowAsked.Check(t, "Daemon.WorkflowWitness.round_replay_keeps_round")
}

func TestLean_no_read_obligation_breaks_workflow_read_join_deadline_met(t *testing.T) {
	routeNoReadObligation.Check(t, "Daemon.Faults.RouteNoReadObligation.no_read_obligation_breaks_workflow_read_join_deadline_met")
}

func TestLean_no_read_obligation_control(t *testing.T) {
	routeNoReadObligation.Check(t, "Daemon.Faults.RouteNoReadObligation.no_read_obligation_control")
}

func TestLean_at_work_point_only_breaks_workflow_asked_closed(t *testing.T) {
	routeAskedAtWorkPointOnly.Check(t, "Daemon.Faults.RouteAskedAtWorkPointOnly.at_work_point_only_breaks_workflow_asked_closed")
}

func TestLean_at_work_point_only_control(t *testing.T) {
	routeAskedAtWorkPointOnly.Check(t, "Daemon.Faults.RouteAskedAtWorkPointOnly.at_work_point_only_control")
}
