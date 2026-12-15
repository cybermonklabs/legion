//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

const witness = "Daemon.WorkflowDeliveryWitness."

var workflowDeliveryStop = leanlink.NewTheorems("../../lean", "Cores.Daemon.WorkflowDeliveryStop",
	witness+"stop_only", witness+"workflow_step_keeps", witness+"stop_fold_step", witness+"stopFold_init",
	witness+"stop_cases", witness+"ready_step", witness+"notice_kept", witness+"route_step_readies",
	witness+"workflow_step_readies", witness+"ready_new")

func TestLean_stop_only(t *testing.T) { workflowDeliveryStop.Check(t, witness+"stop_only") }
func TestLean_workflow_step_keeps(t *testing.T) {
	workflowDeliveryStop.Check(t, witness+"workflow_step_keeps")
}
func TestLean_stop_fold_step(t *testing.T) { workflowDeliveryStop.Check(t, witness+"stop_fold_step") }
func TestLean_stopFold_init(t *testing.T)  { workflowDeliveryStop.Check(t, witness+"stopFold_init") }
func TestLean_stop_cases(t *testing.T)     { workflowDeliveryStop.Check(t, witness+"stop_cases") }
func TestLean_ready_step(t *testing.T)     { workflowDeliveryStop.Check(t, witness+"ready_step") }
func TestLean_notice_kept(t *testing.T)    { workflowDeliveryStop.Check(t, witness+"notice_kept") }
func TestLean_route_step_readies(t *testing.T) {
	workflowDeliveryStop.Check(t, witness+"route_step_readies")
}
func TestLean_workflow_step_readies(t *testing.T) {
	workflowDeliveryStop.Check(t, witness+"workflow_step_readies")
}
func TestLean_ready_new(t *testing.T) { workflowDeliveryStop.Check(t, witness+"ready_new") }

var workflowDeliveryStopRoute = leanlink.NewTheorems("../../lean", "Cores.Daemon.WorkflowDeliveryStopRoute",
	witness+"new_notice_stop", witness+"stop_routed", witness+"issue_found", witness+"paired_open_prev",
	witness+"expects_notice")

func TestLean_new_notice_stop(t *testing.T) {
	workflowDeliveryStopRoute.Check(t, witness+"new_notice_stop")
}
func TestLean_stop_routed(t *testing.T) { workflowDeliveryStopRoute.Check(t, witness+"stop_routed") }
func TestLean_issue_found(t *testing.T) { workflowDeliveryStopRoute.Check(t, witness+"issue_found") }
func TestLean_paired_open_prev(t *testing.T) {
	workflowDeliveryStopRoute.Check(t, witness+"paired_open_prev")
}
func TestLean_expects_notice(t *testing.T) {
	workflowDeliveryStopRoute.Check(t, witness+"expects_notice")
}

var workflowDeliveryReach = leanlink.NewTheorems("../../lean", "Cores.Daemon.WorkflowDeliveryReach",
	witness+"stop_only_fresh", witness+"delivery_preserves", witness+"shown_preserves", witness+"begin_preserves",
	witness+"route_keeps_tableInv", witness+"unrouted_unchanged", witness+"fold_route_inv",
	witness+"carried_route_inv", witness+"delivery_keeps", witness+"shown_keeps")

func TestLean_stop_only_fresh(t *testing.T) {
	workflowDeliveryReach.Check(t, witness+"stop_only_fresh")
}
func TestLean_delivery_preserves(t *testing.T) {
	workflowDeliveryReach.Check(t, witness+"delivery_preserves")
}
func TestLean_shown_preserves(t *testing.T) {
	workflowDeliveryReach.Check(t, witness+"shown_preserves")
}
func TestLean_begin_preserves(t *testing.T) {
	workflowDeliveryReach.Check(t, witness+"begin_preserves")
}
func TestLean_route_keeps_tableInv(t *testing.T) {
	workflowDeliveryReach.Check(t, witness+"route_keeps_tableInv")
}
func TestLean_unrouted_unchanged(t *testing.T) {
	workflowDeliveryReach.Check(t, witness+"unrouted_unchanged")
}
func TestLean_fold_route_inv(t *testing.T) { workflowDeliveryReach.Check(t, witness+"fold_route_inv") }
func TestLean_carried_route_inv(t *testing.T) {
	workflowDeliveryReach.Check(t, witness+"carried_route_inv")
}
func TestLean_delivery_keeps(t *testing.T) { workflowDeliveryReach.Check(t, witness+"delivery_keeps") }
func TestLean_shown_keeps(t *testing.T)    { workflowDeliveryReach.Check(t, witness+"shown_keeps") }

var workflowDeliveryInvariant = leanlink.NewTheorems("../../lean", "Cores.Daemon.WorkflowDeliveryInvariant",
	"Daemon.bindInv_init", "Daemon.facts_preserves", "Daemon.up_preserves", "Daemon.down_preserves",
	"Daemon.tick_preserves", "Daemon.restart_preserves", "Daemon.published_preserves",
	"Daemon.external_notice_ready_preserves", "Daemon.shown_step", "Daemon.shown_step_carry")

func TestLean_bindInv_init(t *testing.T) { workflowDeliveryInvariant.Check(t, "Daemon.bindInv_init") }
func TestLean_facts_preserves(t *testing.T) {
	workflowDeliveryInvariant.Check(t, "Daemon.facts_preserves")
}
func TestLean_up_preserves(t *testing.T) { workflowDeliveryInvariant.Check(t, "Daemon.up_preserves") }
func TestLean_down_preserves(t *testing.T) {
	workflowDeliveryInvariant.Check(t, "Daemon.down_preserves")
}
func TestLean_tick_preserves(t *testing.T) {
	workflowDeliveryInvariant.Check(t, "Daemon.tick_preserves")
}
func TestLean_restart_preserves(t *testing.T) {
	workflowDeliveryInvariant.Check(t, "Daemon.restart_preserves")
}
func TestLean_published_preserves(t *testing.T) {
	workflowDeliveryInvariant.Check(t, "Daemon.published_preserves")
}
func TestLean_external_notice_ready_preserves(t *testing.T) {
	workflowDeliveryInvariant.Check(t, "Daemon.external_notice_ready_preserves")
}
func TestLean_shown_step(t *testing.T) { workflowDeliveryInvariant.Check(t, "Daemon.shown_step") }
func TestLean_shown_step_carry(t *testing.T) {
	workflowDeliveryInvariant.Check(t, "Daemon.shown_step_carry")
}

var workflowDeliveryCarry = leanlink.NewTheorems("../../lean", "Cores.Daemon.WorkflowDeliveryProofs",
	witness+"notice_carry_required_of_inv", witness+"notice_carry_sufficient")

func TestLean_notice_carry_required_of_inv(t *testing.T) {
	workflowDeliveryCarry.Check(t, witness+"notice_carry_required_of_inv")
}
func TestLean_notice_carry_sufficient(t *testing.T) {
	workflowDeliveryCarry.Check(t, witness+"notice_carry_sufficient")
}

const bindingFault = "Daemon.Faults.WorkflowDeliveryBinding."

var workflowDeliveryBinding = leanlink.NewTheorems("../../lean", "Cores.Daemon.Faults.WorkflowDeliveryBinding",
	bindingFault+"skip_binding_refutes", bindingFault+"outside_ready_refutes", bindingFault+"skip_binding_case",
	bindingFault+"outside_ready_case", bindingFault+"shown_without_entry_leaves_binding",
	bindingFault+"no_first_stop_refutes", bindingFault+"first_stop_case", bindingFault+"drop_stopless_refutes",
	bindingFault+"stopless_case")

func TestLean_skip_binding_refutes(t *testing.T) {
	workflowDeliveryBinding.Check(t, bindingFault+"skip_binding_refutes")
}
func TestLean_outside_ready_refutes(t *testing.T) {
	workflowDeliveryBinding.Check(t, bindingFault+"outside_ready_refutes")
}
func TestLean_skip_binding_case(t *testing.T) {
	workflowDeliveryBinding.Check(t, bindingFault+"skip_binding_case")
}
func TestLean_outside_ready_case(t *testing.T) {
	workflowDeliveryBinding.Check(t, bindingFault+"outside_ready_case")
}
func TestLean_shown_without_entry_leaves_binding(t *testing.T) {
	workflowDeliveryBinding.Check(t, bindingFault+"shown_without_entry_leaves_binding")
}
func TestLean_no_first_stop_refutes(t *testing.T) {
	workflowDeliveryBinding.Check(t, bindingFault+"no_first_stop_refutes")
}
func TestLean_first_stop_case(t *testing.T) {
	workflowDeliveryBinding.Check(t, bindingFault+"first_stop_case")
}
func TestLean_drop_stopless_refutes(t *testing.T) {
	workflowDeliveryBinding.Check(t, bindingFault+"drop_stopless_refutes")
}
func TestLean_stopless_case(t *testing.T) {
	workflowDeliveryBinding.Check(t, bindingFault+"stopless_case")
}

const noReady = "AcceptDaemon.NoReady."

var acceptNoReady = leanlink.NewTheorems("../../lean", "Cores.Acceptance.Daemon.ComposedNoReady",
	noReady+"noReady_rejected", noReady+"noReady_step_rejected", noReady+"copy_readies_stop")

func TestLean_noReady_rejected(t *testing.T) { acceptNoReady.Check(t, noReady+"noReady_rejected") }
func TestLean_noReady_step_rejected(t *testing.T) {
	acceptNoReady.Check(t, noReady+"noReady_step_rejected")
}
func TestLean_copy_readies_stop(t *testing.T) { acceptNoReady.Check(t, noReady+"copy_readies_stop") }

const noticeFault = "Daemon.Faults.WorkflowDeliveryNotice."

var workflowDeliveryNoticeCases = leanlink.NewTheorems("../../lean", "Cores.Daemon.Faults.WorkflowDeliveryNotice",
	noticeFault+"publish_fault_case", noticeFault+"wrong_attempt_fault_case", noticeFault+"other_notice_fault_case",
	noticeFault+"dropped_carry_case", noticeFault+"dropped_carry_refutes_sufficient")

func TestLean_publish_fault_case(t *testing.T) {
	workflowDeliveryNoticeCases.Check(t, noticeFault+"publish_fault_case")
}
func TestLean_wrong_attempt_fault_case(t *testing.T) {
	workflowDeliveryNoticeCases.Check(t, noticeFault+"wrong_attempt_fault_case")
}
func TestLean_other_notice_fault_case(t *testing.T) {
	workflowDeliveryNoticeCases.Check(t, noticeFault+"other_notice_fault_case")
}
func TestLean_dropped_carry_case(t *testing.T) {
	workflowDeliveryNoticeCases.Check(t, noticeFault+"dropped_carry_case")
}
func TestLean_dropped_carry_refutes_sufficient(t *testing.T) {
	workflowDeliveryNoticeCases.Check(t, noticeFault+"dropped_carry_refutes_sufficient")
}
