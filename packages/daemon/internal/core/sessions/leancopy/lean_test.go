//go:build leancopy && cgo

package leancopy

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

var codec = &leanlink.Theorems{Project: "../../lean", Module: "Cores.Sessions.Codec", Names: []string{
	"Sessions.state_decode_encode", "Sessions.event_decode_encode", "Sessions.effect_decode_encode",
	"Sessions.limits_decode_encode",
}}

func TestLean_state_decode_encode(t *testing.T)  { codec.Check(t, "Sessions.state_decode_encode") }
func TestLean_event_decode_encode(t *testing.T)  { codec.Check(t, "Sessions.event_decode_encode") }
func TestLean_effect_decode_encode(t *testing.T) { codec.Check(t, "Sessions.effect_decode_encode") }
func TestLean_limits_decode_encode(t *testing.T) { codec.Check(t, "Sessions.limits_decode_encode") }

var proofs = &leanlink.Theorems{Project: "../../lean", Module: "Cores.Sessions.Proofs", Names: []string{
	"Sessions.c5_waits", "Sessions.no_idle_pod_stop",
	"Sessions.relaunch_only_desired", "Sessions.relaunch_started_wanted",
	"Sessions.slot_holders_justified", "Sessions.late_admission_returned", "Sessions.backlog_starts_nothing",
	"Sessions.kept_volume_kept",
	"Sessions.Witness.restoring_justified", "Sessions.Witness.only_then_admits",
}}

func TestLean_c5_waits(t *testing.T)         { proofs.Check(t, "Sessions.c5_waits") }
func TestLean_no_idle_pod_stop(t *testing.T) { proofs.Check(t, "Sessions.no_idle_pod_stop") }
func TestLean_relaunch_only_desired(t *testing.T) {
	proofs.Check(t, "Sessions.relaunch_only_desired")
}

// Clause 1 of RelaunchOnlyDesired.
func TestLean_relaunch_started_wanted(t *testing.T) {
	proofs.Check(t, "Sessions.relaunch_started_wanted")
}

func TestLean_slot_holders_justified(t *testing.T) {
	proofs.Check(t, "Sessions.slot_holders_justified")
}

func TestLean_kept_volume_kept(t *testing.T) { proofs.Check(t, "Sessions.kept_volume_kept") }

// Clauses 2 and 3 of SlotHoldersJustified.
func TestLean_late_admission_returned(t *testing.T) {
	proofs.Check(t, "Sessions.late_admission_returned")
}
func TestLean_backlog_starts_nothing(t *testing.T) {
	proofs.Check(t, "Sessions.backlog_starts_nothing")
}

// The witness run whose last state only the then disjunct of backlogSlotJustified admits.
func TestLean_restoring_justified(t *testing.T) {
	proofs.Check(t, "Sessions.Witness.restoring_justified")
}
func TestLean_only_then_admits(t *testing.T) { proofs.Check(t, "Sessions.Witness.only_then_admits") }
