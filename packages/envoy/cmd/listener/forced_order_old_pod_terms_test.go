//go:build odatrace

// The receive terms of the forced-order rows of a take-over whose old pod lives on
// (forced_order_old_pod_lives_on_test.go), for main's relays, which follow the durable binding, a
// flag with no term: the old pod outlives the take-over by keeping the binding, so on main the rows
// fail, which shows what they catch. The form for relays that keep to the delivery term replaces
// this file where those relays are.

package main

import "testing"

// oldPodTakesTerm gives rig the binding and returns what the take-over does to it, here nothing:
// main's old pod keeps relaying until it is told the binding went.
func oldPodTakesTerm(t *testing.T, rig *relayRig) (outlive func()) {
	t.Helper()
	rig.relays.setOwned(true)
	return func() {}
}

// nextPodTakesTerm gives the next owner the binding.
func nextPodTakesTerm(t *testing.T, rig *relayRig) {
	t.Helper()
	rig.relays.setOwned(true)
}

// oldPodsTermEnds tells the old pod the binding went.
func oldPodsTermEnds(t *testing.T, rig *relayRig) {
	t.Helper()
	rig.relays.setOwned(false)
}
