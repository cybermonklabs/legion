//go:build odatrace

package main

import (
	"context"
	"testing"
	"time"
)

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

func nextPodTakesTerm(t *testing.T, rig *relayRig) {
	t.Helper()
	rig.relays.setOwned(endlessTerm())
}

func oldPodsTermEnds(t *testing.T, rig *relayRig) {
	t.Helper()
	rig.relays.clearOwned(nil)
}
