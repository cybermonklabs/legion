//go:build testhooks

package apitest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
)

// PartyListener is an Envoy with the one session s1, which holds the role reviewer.
func PartyListener(t *testing.T) *envoytest.Envoy {
	t.Helper()
	stand := envoytest.New(t, envoytest.Live("s1", "planner", "aside", "btw", "steer"))
	stand.Hold("reviewer", "s1")
	return stand
}
