//go:build odatrace

// The receive terms of the forced-order rows of a take-over whose old pod lives on
// (forced_order_old_pod_lives_on_test.go), for relays that keep to the delivery term.

package main

import (
	"context"
	"testing"
	"time"
)

// oldPodTakesTerm gives rig a term on pod-a's lease (heldLongLease), bounded by that lease's loss
// deadline, and returns what the take-over does to it: the lease's clock moves past that deadline,
// as it does for a pod cut off from its lease's updates, while the term's context stays live, so
// nothing tells rig's relays the term ended (TestARelayLeavesAMessageArrivingAfterItsTermEndedForTheNextHolder
// ends a term the same way).
func oldPodTakesTerm(t *testing.T, rig *relayRig) (outlive func()) {
	t.Helper()
	clock := newFakeLeaseClock()
	held, _, term := heldLongLease(t, clock)
	rig.relays.setOwned(&relayTerm{ctx: context.Background(), untilLoss: func() time.Duration { return held.UntilLoss(term) }})
	return func() {
		t.Helper()
		clock.advance(30 * time.Second)
		if left := held.UntilLoss(term); left != 0 {
			t.Fatalf("pod-a's lease has %s left before its loss deadline, want none: the take-over comes after the old pod's term ended", left)
		}
	}
}

// nextPodTakesTerm gives the next owner a term that does not end in the row.
func nextPodTakesTerm(t *testing.T, rig *relayRig) {
	t.Helper()
	rig.relays.setOwned(endlessTerm())
}

// oldPodsTermEnds lets the end of the old pod's term reach its relays (durableReceiver.end).
func oldPodsTermEnds(t *testing.T, rig *relayRig) {
	t.Helper()
	rig.relays.clearOwned(nil)
}
