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
