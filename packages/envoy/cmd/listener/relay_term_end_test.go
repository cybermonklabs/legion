package main

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// The relays answer that their term ended (sessionRelays.termEnded, which a release waits for) only
// once they follow no receive term and their runs stopped, within leaseRelaysStopWait of the
// term's end.
func TestTheRelaysAnswerTheirTermEndedOnceTheirRunsStop(t *testing.T) {
	t.Parallel()
	rig, _, _, _ := stopRig(t, "ses_term_end_", func(*sessionRelays) {})
	ctx := testwait.Context(t)
	early, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	if rig.relays.termEnded(early) {
		t.Fatal("the relays answered their term ended while they follow it with a run in flight")
	}
	rig.relays.setOwned(false)
	bound, cancelBound := context.WithTimeout(ctx, leaseRelaysStopWait)
	defer cancelBound()
	began := time.Now()
	if !rig.relays.termEnded(bound) {
		t.Fatalf("the relays' runs did not stop within %v of their term's end", leaseRelaysStopWait)
	}
	t.Logf("the relays' runs stopped %v after their term ended", time.Since(began))
	if !rig.relays.runs.none() {
		t.Fatal("a relay run is in flight after the relays answered their term ended")
	}
}

// The relays' stop closes their capture, so the stopping listener's connection keeps no request on
// the lineage's relay inbox.
func TestTheRelaysStopClosesTheirCapture(t *testing.T) {
	t.Parallel()
	rig, _, _, _ := stopRig(t, "ses_stop_capture_", func(*sessionRelays) {})
	capture := rig.relays.capture
	if capture == nil {
		t.Fatal("the relays hold no capture")
	}
	const consumer = "s-ses_stop_capture"
	capture.follow(captureTestToken, time.Now())
	capture.want(consumer, true)
	capture.mu.Lock()
	sub := capture.held[consumer].sub
	capture.mu.Unlock()
	if sub == nil || !sub.IsValid() {
		t.Fatalf("the capture holds no subscription to %s before the stop", consumer)
	}
	rig.relays.beginStop()
	capture.mu.Lock()
	held := len(capture.held)
	capture.mu.Unlock()
	if sub.IsValid() || held != 0 {
		t.Fatalf("after the relays' stop the capture's subscription is valid %v and it holds %d consumers; want none", sub.IsValid(), held)
	}
}
