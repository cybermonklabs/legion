//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

var workflowStartOrder = leanlink.NewTheorems("../../lean", "Cores.Daemon.Workflow", "Daemon.workPoint_start_order")

var workflowStart = leanlink.NewTheorems("../../lean", "Cores.Daemon.Faults.WorkflowStart",
	"Daemon.Faults.WorkflowStart.start_cases", "Daemon.Faults.WorkflowStart.free_core_closes_started_then_owes_and_opens",
	"Daemon.Faults.WorkflowStart.owner_first_refuted", "Daemon.Faults.WorkflowStart.close_without_owe_refuted",
	"Daemon.Faults.WorkflowStart.free_point_ends_start_tells_no_one",
	"Daemon.Faults.WorkflowStart.owner_first_control", "Daemon.Faults.WorkflowStart.close_without_owe_control")

func TestLean_workPoint_start_order(t *testing.T) {
	workflowStartOrder.Check(t, "Daemon.workPoint_start_order")
}
func TestLean_start_cases(t *testing.T) {
	workflowStart.Check(t, "Daemon.Faults.WorkflowStart.start_cases")
}
func TestLean_free_core_closes_started_then_owes_and_opens(t *testing.T) {
	workflowStart.Check(t, "Daemon.Faults.WorkflowStart.free_core_closes_started_then_owes_and_opens")
}
func TestLean_owner_first_refuted(t *testing.T) {
	workflowStart.Check(t, "Daemon.Faults.WorkflowStart.owner_first_refuted")
}
func TestLean_close_without_owe_refuted(t *testing.T) {
	workflowStart.Check(t, "Daemon.Faults.WorkflowStart.close_without_owe_refuted")
}
func TestLean_free_point_ends_start_tells_no_one(t *testing.T) {
	workflowStart.Check(t, "Daemon.Faults.WorkflowStart.free_point_ends_start_tells_no_one")
}
func TestLean_owner_first_control(t *testing.T) {
	workflowStart.Check(t, "Daemon.Faults.WorkflowStart.owner_first_control")
}
func TestLean_close_without_owe_control(t *testing.T) {
	workflowStart.Check(t, "Daemon.Faults.WorkflowStart.close_without_owe_control")
}
