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
	"Sessions.c5_waits", "Sessions.no_idle_pod_stop", "Sessions.relaunch_started_wanted",
}}

func TestLean_c5_waits(t *testing.T)         { proofs.Check(t, "Sessions.c5_waits") }
func TestLean_no_idle_pod_stop(t *testing.T) { proofs.Check(t, "Sessions.no_idle_pod_stop") }
func TestLean_relaunch_started_wanted(t *testing.T) {
	proofs.Check(t, "Sessions.relaunch_started_wanted")
}
