//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

var workflowDeliveryWitnesses = leanlink.NewTheorems("../../lean", "Cores.Daemon.WorkflowDeliveryProofs",
	"Daemon.WorkflowDeliveryWitness.notice_carry_required",
	"Daemon.WorkflowDeliveryWitness.stop_publish_wrong_attempt_and_matching_carry",
	"Daemon.WorkflowDeliveryWitness.another_notice_carry_keeps_stop",
)

var workflowDeliveryFaults = leanlink.NewTheorems("../../lean", "Cores.Daemon.Faults.WorkflowDeliveryNotice",
	"Daemon.Faults.WorkflowDeliveryNotice.raw_table_carry_witness",
	"Daemon.Faults.WorkflowDeliveryNotice.raw_table_carry_refutes_contract",
	"Daemon.Faults.WorkflowDeliveryNotice.publish_fault_distinguished",
	"Daemon.Faults.WorkflowDeliveryNotice.wrong_attempt_fault_distinguished",
	"Daemon.Faults.WorkflowDeliveryNotice.other_notice_fault_distinguished",
)

func TestLean_notice_carry_required(t *testing.T) {
	workflowDeliveryWitnesses.Check(t, "Daemon.WorkflowDeliveryWitness.notice_carry_required")
}

func TestLean_stop_publish_wrong_attempt_and_matching_carry(t *testing.T) {
	workflowDeliveryWitnesses.Check(t, "Daemon.WorkflowDeliveryWitness.stop_publish_wrong_attempt_and_matching_carry")
}

func TestLean_another_notice_carry_keeps_stop(t *testing.T) {
	workflowDeliveryWitnesses.Check(t, "Daemon.WorkflowDeliveryWitness.another_notice_carry_keeps_stop")
}

func TestLean_raw_table_carry_witness(t *testing.T) {
	workflowDeliveryFaults.Check(t, "Daemon.Faults.WorkflowDeliveryNotice.raw_table_carry_witness")
}

func TestLean_raw_table_carry_refutes_contract(t *testing.T) {
	workflowDeliveryFaults.Check(t, "Daemon.Faults.WorkflowDeliveryNotice.raw_table_carry_refutes_contract")
}

func TestLean_publish_fault_distinguished(t *testing.T) {
	workflowDeliveryFaults.Check(t, "Daemon.Faults.WorkflowDeliveryNotice.publish_fault_distinguished")
}

func TestLean_wrong_attempt_fault_distinguished(t *testing.T) {
	workflowDeliveryFaults.Check(t, "Daemon.Faults.WorkflowDeliveryNotice.wrong_attempt_fault_distinguished")
}

func TestLean_other_notice_fault_distinguished(t *testing.T) {
	workflowDeliveryFaults.Check(t, "Daemon.Faults.WorkflowDeliveryNotice.other_notice_fault_distinguished")
}
