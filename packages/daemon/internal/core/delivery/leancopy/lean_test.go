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
