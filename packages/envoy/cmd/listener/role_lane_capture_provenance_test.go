package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

func pinnedCaptureReadRetainsEarlierProvenance(t *testing.T, stopping bool) {
	t.Helper()
	prefix := "pinned_settlement_retains_earlier_provenance"
	if stopping {
		prefix = "pinned_stop_retains_earlier_provenance"
	}
	rig := newPinRig(t, prefix, "ses_capture_provenance")
	cfg := rig.harness.config
	clk := clocktest.New(time.Now())
	cfg.now, cfg.clock = clk.Now, clk
	cfg.streamCaptures = func(context.Context, string, time.Duration) (bool, bool) { return false, true }
	failure := fmt.Errorf("%w: %w: %w", errEarlierAttemptInProcess, bus.ErrForwardNotStored, nats.ErrNoResponders)
	cfg.forwardRole = func(context.Context, string, contracts.Envelope, string, time.Duration, bus.Keep, holdBound) (func() (bus.StoredAck, error), error) {
		return nil, failure
	}
	cfg = wireTestRoleForwarder(t, cfg)
	f := cfg.roleForwards
	if !f.acquire() {
		t.Fatal(prefix + ": reserve the real forward slot")
	}
	item, _ := laneMessage(t, rig.role, prefix)
	held := roleHeld{slot: true, pinned: rig.first, resolvedAt: clk.Now(), since: clk.Now(), attempts: 1, mayBeStored: true}
	probe := exceptionProbe(t, rig.harness.client)
	if !stopping {
		if f.settleBeforeTheDrop(f.stopCtx, item, held) {
			t.Fatal(prefix + ": settlement dropped a pin whose earlier copy may still be stored")
		}
		if f.outstanding() != 1 || countLogged(rig.harness.logs.String(), roleHeldLine, item.EventID) != 1 {
			t.Fatalf("%s: settlement lost the held message or its reserved slot: outstanding=%d\n%s", prefix, f.outstanding(), rig.harness.logs.String())
		}
	}
	f.stopHolding()
	if stopping {
		f.keepHeld(f.handlerCtx, item, held, roleKeptAtShutdown, failure, time.Time{})
	} else {
		f.keepHeldNow()
		f.settled(t)
	}
	logs := rig.harness.logs.String()
	ends := linesIn(logs, roleHeldUnkeptLine, map[string]any{"event_id": item.EventID})
	if len(ends) != 1 || ends[0]["delivery_status"] != roleStopUnknownStatus || f.outstanding() != 0 {
		t.Fatalf("%s: pinned stop must end unknown and release its slot; ends=%v outstanding=%d\n%s", prefix, ends, f.outstanding(), logs)
	}
	if strings.Contains(logs, `"msg":"listener role forward failed"`) {
		t.Fatalf("%s: an uncaptured read falsely ended the pinned forward normally:\n%s", prefix, logs)
	}
	f.settled(t)
	noException(t, probe)
	if !f.pending.wait(testwait.Context(t)) {
		t.Fatal(prefix + ": pinned settlement leaked pending ownership")
	}
}
