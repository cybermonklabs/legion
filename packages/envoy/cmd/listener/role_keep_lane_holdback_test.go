package main

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestADrainedKeepTimeLaneLeavesTodaysLaneItsBusyClaimRetry holds today's lane to the claim retry
// it has at the base (TestAClaimNoDrainReleasedHoldsTheLaneUntilItsWindowHasPassed): a handover
// that finds another walk's claim outstanding on today's lane pauses bus.KeptRoleClaimWindow and
// walks it again. A keep-time lane whose copies are all finished holds nothing for the holder, and
// its subject stays on the stream for the stream's whole retention, so it must not take that retry
// from today's lane: spec v6 keeps today's lane's walk and claims as they are at the base.
func TestADrainedKeepTimeLaneLeavesTodaysLaneItsBusyClaimRetry(t *testing.T) {
	t.Parallel()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	const (
		role   = "kept-claim-beside-drained-lane"
		holder = "ses_kept_claim_beside_drained_lane"
	)
	ctx := testwait.Context(t)

	// A copy Dispatch kept for 3 hours, which a walk has already finished.
	finished := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "kept-claim-beside-drained-lane-3h")
	if _, err := keepRoleMessage(harness.config, role, finished, bus.Keep{For: 3 * time.Hour, Key: finished.DedupeKey}); err != nil {
		t.Fatalf("keep the 3-hour copy; the listener log says why:\n%s", harness.logs.String())
	}
	long, err := harness.client.LastStoredMessage(ctx, bus.KeptRoleForSubject(3*time.Hour, role))
	if err != nil {
		t.Fatalf("read role %s's 3-hour lane: %v", role, err)
	}
	if _, err := harness.client.PublishCursorAt(ctx, bus.KeptRoleForCursorSubject(3*time.Hour, role), []byte(fmt.Sprintf(`{"kept":%d}`, long.Sequence)), 0); err != nil {
		t.Fatalf("finish role %s's 3-hour lane: %v", role, err)
	}

	// Today's lane: one copy, claimed by a walk that was killed before its forward.
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "kept-claim-beside-drained-lane-00")
	if _, err := keepRoleMessage(harness.config, role, item, bus.Keep{}); err != nil {
		t.Fatalf("keep the copy; the listener log says why:\n%s", harness.logs.String())
	}
	stored, err := harness.client.LastStoredMessage(ctx, bus.KeptRoleSubject(role))
	if err != nil {
		t.Fatalf("read role %s's kept lane: %v", role, err)
	}
	clk := clocktest.New(time.Now())
	claim := []byte(fmt.Sprintf(`{"kept":0,"claiming":%d}`, stored.Sequence))
	if _, err := harness.client.PublishCursorAt(ctx, bus.KeptRoleCursorSubject(role), claim, 0); err != nil {
		t.Fatalf("write the claim role %s's killed drain left: %v", role, err)
	}

	claimRoleWith(t, harness, holder, role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
	cfg := harness.config
	cfg.forwardRole = inlineForward(func(string, contracts.Envelope, string, time.Duration) error { return nil })
	cfg.clock = clk
	heldCtx, cancelHeld := context.WithCancel(ctx)
	defer cancelHeld()
	ended := startDrain(heldCtx, cfg, role, clk.Now)
	end := endedOrPaused(t, clk, bus.KeptRoleClaimWindow, ended)
	cancelHeld()
	if !end.paused {
		t.Fatalf("the handover ended (%v) without its pause of %s before walking today's lane again; a finished 3-hour lane took today's lane's claim retry away", end.err, bus.KeptRoleClaimWindow)
	}
	if err := testwait.Receive(t, "the paused handover to end", ended); err != nil {
		t.Fatalf("the paused handover: %v", err)
	}
}

// TestALaneWhoseHeadCannotBeReadHoldsBackNoOtherLane holds a handover to spec v6's "no copy holds
// back another": today's lane, whose cursor holds a body no reader decodes, is retried while the
// role's claim names a holder, and that retry must not keep the handover from the role's other
// lanes. The role's holder is gone, so a 30-minute copy past its end is the walk's to end with an
// expiry notice. The handover runs on a clock that no row moves, so a pause it waits on lasts
// until its context ends.
func TestALaneWhoseHeadCannotBeReadHoldsBackNoOtherLane(t *testing.T) {
	t.Parallel()
	rig := newHourRig(t)
	listener := rig.listeners[0]
	listener.driveClock(t)
	const role, holder = "kept-lane-behind-a-broken-cursor", "ses_kept_lane_behind_a_broken_cursor"
	rig.goneHolder(holder, role)
	rig.settle(role)

	storeInterleavedLaneCopy(t, rig, role, bus.KeptRoleSubject(role), "", "today-behind-a-broken-cursor")
	if _, err := rig.client().PublishCursorAt(rig.ctx, bus.KeptRoleCursorSubject(role), []byte("not a cursor"), 0); err != nil {
		t.Fatalf("write the cursor no reader decodes: %v", err)
	}
	short := storeInterleavedLaneCopy(t, rig, role, bus.KeptRoleForSubject(30*time.Minute, role), "30m", "short-behind-a-broken-cursor")
	rig.holdClock(short.Time.Add(31 * time.Minute))

	ctx, cancel := context.WithTimeout(rig.ctx, 5*time.Second)
	defer cancel()
	_ = drainKeptRole(ctx, listener.cfg, role, rig.now)
	if got := rig.expiryNotices(role); len(got) != 1 || got[0].notice.Sequence != short.Sequence {
		t.Fatalf("expiry notices after a handover with a broken cursor on today's lane = %+v, want the 30-minute copy's notice at %d", got, short.Sequence)
	}
}
