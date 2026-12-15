//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

var codec = &leanlink.Theorems{Project: "../../lean", Module: "Cores.Delivery.Codec", Names: []string{
	"Delivery.state_decode_encode", "Delivery.event_decode_encode", "Delivery.effects_decode_encode",
	"Delivery.limits_decode_encode",
}}

func TestLean_state_decode_encode(t *testing.T)   { codec.Check(t, "Delivery.state_decode_encode") }
func TestLean_event_decode_encode(t *testing.T)   { codec.Check(t, "Delivery.event_decode_encode") }
func TestLean_effects_decode_encode(t *testing.T) { codec.Check(t, "Delivery.effects_decode_encode") }
func TestLean_limits_decode_encode(t *testing.T)  { codec.Check(t, "Delivery.limits_decode_encode") }

var sendProofs = &leanlink.Theorems{Project: "../../lean", Module: "Cores.Delivery.SendProofs",
	Names: []string{"Delivery.send_not_held_by_other_claim"}}

// L14: another claim's turn or report never holds a send, after every step of the copy.
func TestLean_send_not_held_by_other_claim(t *testing.T) {
	sendProofs.Check(t, "Delivery.send_not_held_by_other_claim")
}

var witnesses = &leanlink.Theorems{Project: "../../lean", Module: "Cores.Delivery.Witnesses", Names: []string{
	"Delivery.Witness.otherBusy_reached", "Delivery.Witness.otherBusy_sends", "Delivery.Witness.otherBusy_ready",
}}

func TestLean_otherBusy_reached(t *testing.T) {
	witnesses.Check(t, "Delivery.Witness.otherBusy_reached")
}
func TestLean_otherBusy_sends(t *testing.T) { witnesses.Check(t, "Delivery.Witness.otherBusy_sends") }
func TestLean_otherBusy_ready(t *testing.T) { witnesses.Check(t, "Delivery.Witness.otherBusy_ready") }

// The rule fault of L14 (adoptionHeld put back) refutes the theorem on the witness sequence, and the
// unchanged copy sends on the same sequence in the same build.
var faultL14 = &leanlink.Theorems{Project: "../../lean", Module: "Cores.Delivery.Faults.L14", Names: []string{
	"Delivery.Faults.L14.refutes", "Delivery.Faults.L14.valid",
}}

func TestLean_held_send_breaks_send_not_held_by_other_claim(t *testing.T) {
	faultL14.Check(t, "Delivery.Faults.L14.refutes")
}

func TestLean_unchanged_copy_sends_where_the_fault_holds(t *testing.T) {
	faultL14.Check(t, "Delivery.Faults.L14.valid")
}

// The delivery core's part of contract C5, over the copy for every Limits and every state.
var c5 = &leanlink.Theorems{Project: "../../lean", Module: "Cores.Delivery.C5Proofs", Names: []string{
	"Delivery.delivery_opens_shaped", "Delivery.delivery_close_at_outcome", "Delivery.delivery_moot_at_withdrawing",
	"Delivery.delivery_carried_only_at_show", "Delivery.delivery_work_point_keeps",
}}

func TestLean_delivery_opens_shaped(t *testing.T) { c5.Check(t, "Delivery.delivery_opens_shaped") }
func TestLean_delivery_close_at_outcome(t *testing.T) {
	c5.Check(t, "Delivery.delivery_close_at_outcome")
}
func TestLean_delivery_moot_at_withdrawing(t *testing.T) {
	c5.Check(t, "Delivery.delivery_moot_at_withdrawing")
}
func TestLean_delivery_carried_only_at_show(t *testing.T) {
	c5.Check(t, "Delivery.delivery_carried_only_at_show")
}
func TestLean_delivery_work_point_keeps(t *testing.T) {
	c5.Check(t, "Delivery.delivery_work_point_keeps")
}

// c5Fault is a planted fault of a C5 theorem: its refutation, and the unchanged copy's case at the
// same event, in the same module.
func c5Fault(module string) *leanlink.Theorems {
	prefix := "Delivery.Faults." + module + "."
	return &leanlink.Theorems{Project: "../../lean", Module: "Cores.Delivery.Faults." + module,
		Names: []string{prefix + "refutes", prefix + "valid"}}
}

var (
	openUnderNoticeBound = c5Fault("OpenUnderNoticeBound")
	closeAtWithdrawal    = c5Fault("CloseAtWithdrawal")
	mootAtDown           = c5Fault("MootAtDown")
	carriedAtAcceptance  = c5Fault("CarriedAtAcceptance")
	closeAtWorkPoint     = c5Fault("CloseAtWorkPoint")
)

func TestLean_open_under_notice_bound_breaks_delivery_opens_shaped(t *testing.T) {
	openUnderNoticeBound.Check(t, openUnderNoticeBound.Names[0])
	openUnderNoticeBound.Check(t, openUnderNoticeBound.Names[1])
}

func TestLean_close_at_withdrawal_breaks_delivery_close_at_outcome(t *testing.T) {
	closeAtWithdrawal.Check(t, closeAtWithdrawal.Names[0])
	closeAtWithdrawal.Check(t, closeAtWithdrawal.Names[1])
}

func TestLean_moot_at_down_breaks_delivery_moot_at_withdrawing(t *testing.T) {
	mootAtDown.Check(t, mootAtDown.Names[0])
	mootAtDown.Check(t, mootAtDown.Names[1])
}

func TestLean_carried_at_acceptance_breaks_delivery_carried_only_at_show(t *testing.T) {
	carriedAtAcceptance.Check(t, carriedAtAcceptance.Names[0])
	carriedAtAcceptance.Check(t, carriedAtAcceptance.Names[1])
}

func TestLean_close_at_work_point_breaks_delivery_work_point_keeps(t *testing.T) {
	closeAtWorkPoint.Check(t, closeAtWorkPoint.Names[0])
	closeAtWorkPoint.Check(t, closeAtWorkPoint.Names[1])
}

// The triggering events open their obligation, and a show carries its notice.
var c5Triggers = &leanlink.Theorems{Project: "../../lean", Module: "Cores.Delivery.C5Triggers", Names: []string{
	"Delivery.delivery_opens_at_trigger", "Delivery.delivery_show_carries", "Delivery.delivery_carried_matches_attempt",
}}

func TestLean_delivery_opens_at_trigger(t *testing.T) {
	c5Triggers.Check(t, "Delivery.delivery_opens_at_trigger")
}

func TestLean_delivery_show_carries(t *testing.T) {
	c5Triggers.Check(t, "Delivery.delivery_show_carries")
}

func TestLean_delivery_carried_matches_attempt(t *testing.T) {
	c5Triggers.Check(t, "Delivery.delivery_carried_matches_attempt")
}

var (
	openNoTaskReady     = c5Fault("OpenNoTaskReady")
	showNeedsAcceptance = c5Fault("ShowNeedsAcceptance")
	shownWrongAttempt   = c5Fault("ShownWrongAttempt")
)

func TestLean_no_open_at_task_ready_breaks_delivery_opens_at_trigger(t *testing.T) {
	openNoTaskReady.Check(t, openNoTaskReady.Names[0])
	openNoTaskReady.Check(t, openNoTaskReady.Names[1])
}

func TestLean_show_needs_acceptance_breaks_delivery_show_carries(t *testing.T) {
	showNeedsAcceptance.Check(t, showNeedsAcceptance.Names[0])
	showNeedsAcceptance.Check(t, showNeedsAcceptance.Names[1])
}

func TestLean_wrong_attempt_breaks_delivery_carried_matches_attempt(t *testing.T) {
	shownWrongAttempt.Check(t, shownWrongAttempt.Names[0])
	shownWrongAttempt.Check(t, shownWrongAttempt.Names[1])
}
