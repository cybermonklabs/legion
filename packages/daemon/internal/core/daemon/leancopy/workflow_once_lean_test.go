//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

const (
	routeDropController = "Daemon.Faults.RouteDropController."
	routeWitness        = "Daemon.WorkflowWitness."
)

var (
	workflowOnce = leanlink.NewTheorems("../../lean", "Cores.Daemon.WorkflowOnce",
		"Daemon.workflow_effect_ids", "Daemon.workflow_acts_once",
		routeWitness+"workflow_effect_ids_coverage", routeWitness+"workflow_acts_once_coverage")
	workflowWitnesses = leanlink.NewTheorems("../../lean", "Cores.Daemon.WorkflowWitnesses",
		routeWitness+"one_run_each_kind", routeWitness+"await_agent_routed",
		routeWitness+"agent_available_routed", routeWitness+"agent_waits_withdrawn_routed",
		routeWitness+"settle_routed", routeWitness+"settle_run_end_routed", routeWitness+"settle_start_routed",
		routeWitness+"merge_routed", routeWitness+"workflow_outage_new_item_coverage")
	routeDropControllerFault = leanlink.NewTheorems("../../lean", "Cores.Daemon.Faults.RouteDropController",
		routeDropController+"drop_controller_breaks_workflow_controller_told",
		routeDropController+"drop_controller_control")
	lateOutagePointInt64 = leanlink.NewTheorems("../../lean", "Cores.Daemon.Faults.LateOutagePointInt64",
		"Daemon.Faults.late_outage_point_breaks_deadline_met_int64",
		"Daemon.Faults.late_outage_point_int64_control")
	routeLaterInt64 = leanlink.NewTheorems("../../lean", "Cores.Daemon.Faults.RouteLaterInt64",
		"Daemon.Faults.RouteLater.later_route_breaks_workflow_deadline_met_int64")
	routeTellTwice = leanlink.NewTheorems("../../lean", "Cores.Daemon.Faults.RouteTellTwice",
		"Daemon.Faults.RouteTellTwice.tell_twice_breaks_workflow_acts_once",
		"Daemon.Faults.RouteTellTwice.tell_twice_control")
)

func TestLean_workflow_effect_ids(t *testing.T) {
	workflowOnce.Check(t, "Daemon.workflow_effect_ids")
}
func TestLean_workflow_acts_once(t *testing.T) {
	workflowOnce.Check(t, "Daemon.workflow_acts_once")
}
func TestLean_workflow_effect_ids_coverage(t *testing.T) {
	workflowOnce.Check(t, routeWitness+"workflow_effect_ids_coverage")
}
func TestLean_workflow_acts_once_coverage(t *testing.T) {
	workflowOnce.Check(t, routeWitness+"workflow_acts_once_coverage")
}

func TestLean_one_run_each_kind(t *testing.T) {
	workflowWitnesses.Check(t, routeWitness+"one_run_each_kind")
}
func TestLean_await_agent_routed(t *testing.T) {
	workflowWitnesses.Check(t, routeWitness+"await_agent_routed")
}
func TestLean_agent_available_routed(t *testing.T) {
	workflowWitnesses.Check(t, routeWitness+"agent_available_routed")
}
func TestLean_agent_waits_withdrawn_routed(t *testing.T) {
	workflowWitnesses.Check(t, routeWitness+"agent_waits_withdrawn_routed")
}
func TestLean_settle_routed(t *testing.T) {
	workflowWitnesses.Check(t, routeWitness+"settle_routed")
}
func TestLean_settle_run_end_routed(t *testing.T) {
	workflowWitnesses.Check(t, routeWitness+"settle_run_end_routed")
}
func TestLean_settle_start_routed(t *testing.T) {
	workflowWitnesses.Check(t, routeWitness+"settle_start_routed")
}
func TestLean_merge_routed(t *testing.T) {
	workflowWitnesses.Check(t, routeWitness+"merge_routed")
}
func TestLean_workflow_outage_new_item_coverage(t *testing.T) {
	workflowWitnesses.Check(t, routeWitness+"workflow_outage_new_item_coverage")
}

func TestLean_drop_controller_breaks_workflow_controller_told(t *testing.T) {
	routeDropControllerFault.Check(t, routeDropController+"drop_controller_breaks_workflow_controller_told")
}
func TestLean_drop_controller_control(t *testing.T) {
	routeDropControllerFault.Check(t, routeDropController+"drop_controller_control")
}
func TestLean_late_outage_point_breaks_deadline_met_int64(t *testing.T) {
	lateOutagePointInt64.Check(t, "Daemon.Faults.late_outage_point_breaks_deadline_met_int64")
}
func TestLean_late_outage_point_int64_control(t *testing.T) {
	lateOutagePointInt64.Check(t, "Daemon.Faults.late_outage_point_int64_control")
}
func TestLean_later_route_breaks_workflow_deadline_met_int64(t *testing.T) {
	routeLaterInt64.Check(t, "Daemon.Faults.RouteLater.later_route_breaks_workflow_deadline_met_int64")
}
func TestLean_tell_twice_breaks_workflow_acts_once(t *testing.T) {
	routeTellTwice.Check(t, "Daemon.Faults.RouteTellTwice.tell_twice_breaks_workflow_acts_once")
}
func TestLean_tell_twice_control(t *testing.T) {
	routeTellTwice.Check(t, "Daemon.Faults.RouteTellTwice.tell_twice_control")
}
