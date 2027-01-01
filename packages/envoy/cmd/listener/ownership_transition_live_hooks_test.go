//go:build testhooks

package main

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// The latch must retain a receive-term loss even if the next term takes ownership before the
// relay loop drains. The package rows cover returned runs and repeated callbacks. The live row
// checks the old runs' requests against the broker and joins the new run to the next term's bind.
func TestOwnershipLossThenGainBeforeLoopDrainEndsTheOldRelay(t *testing.T) {
	t.Parallel()
	t.Run("package timing rows", ownershipTimingRows)
	t.Run("live loss and gain before one drain", ownershipLossBeforeDrain)
}

type ownershipPullEvents struct{ requests chan bus.PullRequest }

func (*ownershipPullEvents) BeforeRequest(context.Context, bus.PullRequest) {}

func (o *ownershipPullEvents) RequestSent(request bus.PullRequest, _ error) {
	o.requests <- request
}

func ownershipTimingRows(t *testing.T) {
	for _, row := range []struct {
		name     string
		returned bool
		flips    []bool
		trueLogs int
		falses   int
	}{
		{name: "live run", flips: []bool{false, true}, trueLogs: 2, falses: 1},
		{name: "returned run", returned: true, flips: []bool{false, true}, trueLogs: 2, falses: 1},
		{name: "repeated transitions", flips: []bool{false, true, false, true}, trueLogs: 3, falses: 2},
		{name: "repeated booleans", flips: []bool{true, false, false, true, true}, trueLogs: 2, falses: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newOutcomeRig(t)
			requests := &ownershipPullEvents{requests: make(chan bus.PullRequest, 64)}
			rig.deps.consumers.consumers.SetPullObserver(requests)
			gate := newLoopGate(t, rig.relays)
			rig.relays.clearOwned(nil)
			if rig.relays.ownershipLost || ownershipLines(rig, false) != 0 {
				t.Error("a repeated false while unowned latched a loss or logged a transition")
			}
			rig.relays.setOwned(endlessTerm())
			const sessionID = "ses_ownership_timing"
			standIn, open := rig.openReceipt(t, sessionID)
			old, _ := rig.relayOf(sessionID)
			run := rig.runOf(t, open)
			if row.returned {
				returnRun(t, relayEndCase{rig: rig, sessionID: sessionID, standIn: standIn, open: open})
				if _, err := rig.consumers.Ensure(testwait.Context(t), sessionID, []string{contracts.LegacyAgentSubject(sessionID)}, 0); err != nil {
					t.Fatal(err)
				}
			}
			standIn.silent.Store(true)
			gate.holdLoop(t, rig.relays)
			for _, owned := range row.flips {
				if owned {
					rig.relays.setOwned(endlessTerm())
				} else {
					rig.relays.clearOwned(nil)
				}
			}
			rig.relays.eventsMu.Lock()
			lost := rig.relays.ownershipLost
			rig.relays.eventsMu.Unlock()
			if !lost {
				t.Error("the later gain erased the pending loss")
			}
			gate.release()
			ctx, cancel := context.WithTimeout(testwait.Context(t), 5*time.Second)
			defer cancel()
			newRelay := false
			for !newRelay && ctx.Err() == nil {
				select {
				case request := <-requests.requests:
					newRelay = request.Origin.RelayID != old.id
				case <-ctx.Done():
				}
			}
			if !newRelay {
				t.Error("missing new relay start after the coalesced transitions")
			}
			select {
			case <-run.done:
			case <-ctx.Done():
				t.Error("missing old run exit after the coalesced transitions")
			}
			if wrong := (outcomeCounts{openReceiptsTotalMetric: 1, openReceiptsMetric: 0}).mismatches(t, rig.met); wrong != "" {
				t.Error(wrong)
			}
			if ownershipLines(rig, true) != row.trueLogs || ownershipLines(rig, false) != row.falses {
				t.Errorf("ownership transition logs: true=%d false=%d, want %d and %d",
					ownershipLines(rig, true), ownershipLines(rig, false), row.trueLogs, row.falses)
			}
		})
	}
}
