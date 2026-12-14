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

func TestLean_otherBusy_reached(t *testing.T) { witnesses.Check(t, "Delivery.Witness.otherBusy_reached") }
func TestLean_otherBusy_sends(t *testing.T)   { witnesses.Check(t, "Delivery.Witness.otherBusy_sends") }
func TestLean_otherBusy_ready(t *testing.T)   { witnesses.Check(t, "Delivery.Witness.otherBusy_ready") }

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
