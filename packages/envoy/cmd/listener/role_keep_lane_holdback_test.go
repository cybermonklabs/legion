package main

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestADrainedKeepTimeLaneLeavesTheDefaultLaneItsBusyClaimRetry holds the default lane to its claim retry
// (TestAClaimNoDrainReleasedHoldsTheLaneUntilItsWindowHasPassed): a handover that finds another
// walk's claim outstanding on the default lane pauses bus.KeptRoleClaimWindow and walks it again.
// A keep-time lane whose copies are all finished holds nothing for the holder, and its subject
// stays on the stream for the stream's whole retention, so it must not take that retry from the
// default lane.
func TestADrainedKeepTimeLaneLeavesTheDefaultLaneItsBusyClaimRetry(t *testing.T) {
	t.Parallel()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	const (
		role   = "kept-claim-beside-drained-lane"
		holder = "ses_kept_claim_beside_drained_lane"
	)
	ctx := testwait.Context(t)

	// A copy Dispatch kept for 3 hours, which a walk has already finished.
	finished := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "kept-claim-beside-drained-lane-3h")
	if _, err := keepRoleMessage(context.Background(), harness.config, role, finished, bus.Keep{For: 3 * time.Hour, Key: finished.DedupeKey}); err != nil {
		t.Fatalf("keep the 3-hour copy; the listener log says why:\n%s", harness.logs.String())
	}
	long, err := harness.client.LastStoredMessage(ctx, bus.KeptRoleForSubject(3*time.Hour, role))
	if err != nil {
		t.Fatalf("read role %s's 3-hour lane: %v", role, err)
	}
	if _, err := harness.client.PublishCursorAt(ctx, bus.KeptRoleForCursorSubject(3*time.Hour, role), []byte(fmt.Sprintf(`{"kept":%d}`, long.Sequence)), 0); err != nil {
		t.Fatalf("finish role %s's 3-hour lane: %v", role, err)
	}

	// The default lane: one copy, claimed by a walk that was killed before its forward.
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "kept-claim-beside-drained-lane-00")
	if _, err := keepRoleMessage(context.Background(), harness.config, role, item, bus.Keep{}); err != nil {
		t.Fatalf("keep the copy; the listener log says why:\n%s", harness.logs.String())
	}
	stored, err := harness.client.LastStoredMessage(ctx, bus.KeptRoleSubject(role))
	if err != nil {
		t.Fatalf("read role %s's kept lane: %v", role, err)
	}
	clk := newClaimPauseClock()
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
	end := endedOrClaimPaused(t, clk, ended)
	cancelHeld()
	if !end.paused {
		t.Fatalf("the handover ended (%v) without its pause of %s before walking the default lane again; a finished 3-hour lane took the default lane's claim retry away", end.err, bus.KeptRoleClaimWindow)
	}
	if err := testwait.Receive(t, "the paused handover to end", ended); err != nil {
		t.Fatalf("the paused handover: %v", err)
	}
}

// TestALaneWhoseHeadCannotBeReadHoldsBackNoOtherLane holds a handover to the rule "no copy holds
// back another": the default lane, whose cursor holds a body no reader decodes, is retried while the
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

	storeInterleavedLaneCopy(t, rig, role, bus.KeptRoleSubject(role), "", "default-behind-a-broken-cursor")
	if _, err := rig.client().PublishCursorAt(rig.ctx, bus.KeptRoleCursorSubject(role), []byte("not a cursor"), 0); err != nil {
		t.Fatalf("write the cursor no reader decodes: %v", err)
	}
	short := storeInterleavedLaneCopy(t, rig, role, bus.KeptRoleForSubject(30*time.Minute, role), "30m", "short-behind-a-broken-cursor")
	rig.holdClock(short.Time.Add(31 * time.Minute))

	ctx, cancel := context.WithTimeout(rig.ctx, 5*time.Second)
	defer cancel()
	_ = drainKeptRole(ctx, listener.cfg, role, rig.now)
	if got := rig.expiryNotices(role); len(got) != 1 || got[0].notice.Sequence != short.Sequence {
		t.Fatalf("expiry notices after a handover with a broken cursor on the default lane = %+v, want the 30-minute copy's notice at %d", got, short.Sequence)
	}
}

func TestALaneDiscoveryThatIsNotAnsweredStillWalksTheDefaultLane(t *testing.T) {
	t.Parallel()
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$JS.API.STREAM.INFO."+bus.Stream)
	rig := newHourRigOn(t, relay.URL())
	listener := rig.listeners[0]
	clk := listener.driveClock(t)
	const role = "kept-lane-discovery-unanswered"
	stored := rig.keep(role, outboxCopy(role, "", "default-with-unanswered-discovery"))
	rig.holdClock(stored.stored.Add(roleKeepWindow + time.Minute))

	ctx, cancel := context.WithCancel(rig.ctx)
	defer cancel()
	relay.Arm(1)
	ended := startDrain(ctx, listener.cfg, role, rig.now)
	testwait.Eventually(t, "the relay to drop the keep-time lane discovery request", func() bool { return relay.Sent() > 0 })
	clk.Advance(roleKeepDrainWindow)
	err := testwait.Receive(t, "the handover to return after the lane discovery's drain window", ended)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the handover returned %v, want the lane discovery's deadline error", err)
	}
	if got := rig.expiryNotices(role); len(got) != 1 || got[0].notice.Sequence != stored.sequence {
		t.Fatalf("expiry notices after unanswered lane discovery = %+v, want the default lane copy's notice at %d", got, stored.sequence)
	}
}

func TestASweepDoesNotReportLaneDiscoveryItsShutdownCancelled(t *testing.T) {
	t.Parallel()
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$JS.API.STREAM.INFO."+bus.Stream)
	client := setupPublishTestClientOn(t, relay.URL())
	harness := newListenerDeliveryHarnessOn(t, client)
	const role, previous = "sweep-shutdown-lane-discovery", "ses_sweep_shutdown_lane_discovery"
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()

	// The sweep discovers lanes again only after a takeover pass tries to store a copy.
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, role+"-00")
	ack, err := client.PublishStoredAck(ctx, contracts.LegacyAgentSubject(previous), item, "")
	if err != nil {
		t.Fatalf("store the previous holder's message: %v", err)
	}
	record := bus.TakeoverRecord{Role: role, Previous: previous, ClaimedAt: time.Now().UnixMilli(), Next: ack.Sequence}
	if err := client.WriteTakeoverRecord(ctx, bus.TakeoverSubject(role, previous, id.New()), record); err != nil {
		t.Fatalf("write the takeover record: %v", err)
	}
	records, err := client.TakeoverRecords(ctx, role)
	if err != nil || len(records) != 1 {
		t.Fatalf("read the takeover record: got %v, %v; want one record", records, err)
	}

	// Before it stores the copy, the pass reads the frame's withdrawal index with one filtered
	// stream info request (readPromptWithdrawal). The next request is discovery.
	relay.PassThenDrop(1, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		handOverSweptRole(ctx, harness.config, role, records, nil, func() {})
	}()
	testwait.Eventually(t, "the relay to drop the sweep's lane discovery request", func() bool { return relay.Sent() > 1 })
	cancel()
	testwait.Receive(t, "the cancelled sweep handover to return", done)
	if lines := linesIn(harness.logs.String(), "listener kept role drain failed", map[string]any{"role": role, "level": "ERROR"}); len(lines) != 0 {
		t.Fatalf("the cancelled lane discovery logged %d drain errors, want none: %v", len(lines), lines)
	}
}

func TestASweepWhoseLaneDiscoveryFailsStillWalksTheDefaultLane(t *testing.T) {
	t.Parallel()
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$JS.API.STREAM.INFO."+bus.Stream)
	rig := newHourRigOn(t, relay.URL())
	listener := rig.listeners[0]
	clk := listener.driveClock(t)
	client := rig.client()
	const role, previous = "sweep-failed-lane-discovery", "ses_sweep_failed_lane_discovery"
	const keepFor = 30 * time.Minute
	ctx, cancel := context.WithCancel(rig.ctx)
	defer cancel()

	short := storeInterleavedLaneCopy(t, rig, role, bus.KeptRoleForSubject(keepFor, role), "30m", "short-before-takeover")
	item := outboxCopy(role, "", "default-from-takeover")
	ack, err := client.PublishStoredAck(ctx, contracts.LegacyAgentSubject(previous), item, "")
	if err != nil {
		t.Fatalf("store the previous holder's message: %v", err)
	}
	record := bus.TakeoverRecord{Role: role, Previous: previous, ClaimedAt: time.Now().UnixMilli(), Next: ack.Sequence}
	if err := client.WriteTakeoverRecord(ctx, bus.TakeoverSubject(role, previous, id.New()), record); err != nil {
		t.Fatalf("write the takeover record: %v", err)
	}
	records, err := client.TakeoverRecords(ctx, role)
	if err != nil || len(records) != 1 {
		t.Fatalf("read the takeover record: got %v, %v; want one record", records, err)
	}

	// The pass starts at record.Next. Before it stores the copy, it reads the frame's withdrawal
	// index with one filtered stream info request (readPromptWithdrawal). The next request is
	// discovery.
	relay.PassThenDrop(1, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		handOverSweptRole(ctx, listener.cfg, role, records, []keptLane{{role: role, keepFor: keepFor}}, func() {})
	}()
	testwait.Eventually(t, "the relay to drop the sweep's lane discovery request", func() bool { return relay.Sent() > 1 })
	stored, err := client.LastStoredMessage(ctx, bus.KeptRoleSubject(role))
	if err != nil {
		t.Fatalf("read the default lane copy stored by the takeover pass before discovery: %v", err)
	}
	rig.holdClock(stored.Time.Add(roleKeepWindow + time.Minute))
	clk.Advance(roleKeepDrainWindow)
	testwait.Receive(t, "the sweep handover to return after the lane discovery's drain window", done)

	cursor, err := client.ReadKeptRoleCursor(ctx, role)
	if err != nil || cursor.Cursor.Kept != stored.Sequence {
		t.Fatalf("default lane cursor after failed discovery = %d (%v), want the takeover copy's sequence %d", cursor.Cursor.Kept, err, stored.Sequence)
	}
	shortCursor, err := client.ReadKeptRoleCursorAt(ctx, role, bus.KeptRoleForCursorSubject(keepFor, role))
	if err != nil || shortCursor.Cursor.Kept != short.Sequence || shortCursor.Sequence <= cursor.Sequence {
		t.Fatalf("30-minute lane cursor after failed discovery = %+v (%v), want it to finish copy %d after the default lane's cursor at %d", shortCursor, err, short.Sequence, cursor.Sequence)
	}
}
