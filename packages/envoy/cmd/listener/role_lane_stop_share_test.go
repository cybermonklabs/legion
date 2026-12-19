package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

// This row names the stop's deadline and its shares (keepHeldNow's end, roleStopLineReserve,
// roleStopForwardMin), which the forwarder before it did not have; the rows that build against it
// are in role_lane_deadline_rows_test.go.

// A pinned message the stop reaches with too little of its deadline left for a forward once more
// (reforwardShare, roleStopForwardMin) makes no forward and, the outcome of the forward that
// pinned it unknown, no keep either: it ends at once under the stop rule as stop_unknown, its line
// naming why no forward was made. The forward that pins it is still in flight at the stop, and
// ends only when what is left of the stop's deadline is under roleStopForwardMin.
func TestAPinnedMessageTheStopLeavesNoTimeToForwardEndsAtOnceUnderTheStopRule(t *testing.T) {
	// Not parallel: time.Sleep consumes keepHeldNow's 1.75 s deadline down to roleStopForwardMin before releasing the forward.
	harness := newListenerDeliveryHarness(t)
	const role = "pinned-at-the-stop-late"
	claimFor(t, harness, role, "ses_pinned_late")
	entered, release := make(chan struct{}), make(chan struct{})
	var forwards atomic.Int32
	cfg := harness.config
	cfg.forwardRole = func(context.Context, string, contracts.Envelope, string, time.Duration, bus.Keep, holdBound) (func() (bus.StoredAck, error), error) {
		if forwards.Add(1) > 1 {
			return func() (bus.StoredAck, error) { return bus.StoredAck{}, nil }, nil
		}
		return func() (bus.StoredAck, error) {
			close(entered)
			<-release
			return bus.StoredAck{}, stalledForward
		}, nil
	}
	cfg = wireTestRoleForwarder(t, cfg)
	forwarder := cfg.roleForwards
	item, msg := laneMessage(t, role, "pinned-at-the-stop-late")

	coreNATSDeliveryHandler(cfg)(msg)
	<-entered
	forwarder.stopHolding()
	keepBy := forwarder.keepHeldNow().Add(-roleStopLineReserve)
	// The stop's share is the row's subject: the forward that pins the message ends only once less
	// than roleStopForwardMin of the stop's deadline is left, and that deadline runs on the wall
	// clock (keepHeldNow, reforwardShare), so the row spends it on the wall clock too.
	time.Sleep(time.Until(keepBy.Add(-roleStopForwardMin)))
	close(release)
	forwarder.settled(t)

	logs := harness.logs.String()
	if got := forwards.Load(); got != 1 {
		t.Fatalf("the lane made %d forwards, want only the one in flight at the stop:\n%s", got, logs)
	}
	ends := linesIn(logs, roleHeldUnkeptLine, map[string]any{"event_id": item.EventID})
	if len(ends) != 1 || ends[0]["delivery_status"] != roleStopUnknownStatus || ends[0]["no_forward"] != errStopLeftNoForward.Error() {
		t.Fatalf("the stop rule's lines %v, want one naming %s and that the stop left no time for a forward:\n%s", ends, roleStopUnknownStatus, logs)
	}
	if kept := linesIn(logs, keptLine, map[string]any{"event_id": item.EventID}); len(kept) != 0 {
		t.Fatalf("kept lines %v, want none: the forward that pinned the message may be stored:\n%s", kept, logs)
	}
}
