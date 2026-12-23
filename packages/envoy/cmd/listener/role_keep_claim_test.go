package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A drain that ended on a forward it could not make loses neither that copy nor the lane behind
// it. The drain claims a copy before it forwards it and moves the cursor past it only once the
// forward is done, so the role's next drain reads the copy the forward never reached again, and
// then the copies that drain never got to - where a cursor advanced at the claim left the failed
// copy behind and offered no later drain a copy nothing delivered.
//
// The failure is on the second of four copies, which is what makes this case its own beside
// TestAKeptCopyItsDrainNeverForwardedStillReachesTheRolesHolder: the copy before it was forwarded
// and confirmed, so it is not handed over twice, and the two copies after it were never read by
// the drain that failed and must still be delivered.
func TestADrainThatFailedAForwardLeavesThatCopyAndTheRestToTheNextDrain(t *testing.T) {
	t.Parallel()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	const (
		role   = "kept-forward-failed"
		holder = "ses_kept_forward_failed"
		copies = 4
	)
	var keys []string
	for i := range copies {
		item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, fmt.Sprintf("kept-forward-failed-%02d", i))
		if _, err := keepRoleMessage(harness.config, role, item, bus.Keep{}); err != nil {
			t.Fatalf("keep copy %d; the listener log says why:\n%s", i, harness.logs.String())
		}
		keys = append(keys, roleForwardDedupePrefix+item.DedupeKey)
	}

	entry := session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}
	ctx := testwait.Context(t)
	claimRoleWith(t, harness, holder, role, entry)

	var attempted []string
	failedForward := make(chan struct{}, 1)
	clk := clocktest.New(time.Now())
	failing := harness.config
	failing.clock = clk
	failing.forwardRole = inlineForward(func(_ string, forwarded contracts.Envelope, _ string, _ time.Duration) error {
		attempted = append(attempted, forwarded.DedupeKey)
		if len(attempted) < 2 {
			return nil
		}
		if _, err := harness.registry.Remove(ctx, holder, []string{contracts.RoleTopicPrefix + role}, store.RoleReleaseAuthority{Force: true}, nil); err != nil {
			t.Errorf("release %s's claim of %s: %v", holder, role, err)
		}
		select {
		case failedForward <- struct{}{}:
		default:
		}
		return errors.New("the forward this listener ended on")
	})
	ended := startDrain(ctx, failing, role, time.Now)
	testwait.Receive(t, "the first walk's second forward, which fails", failedForward)
	passHandoverPause(t, clk, roleKeepDrainRetryPause)
	if err := testwait.Receive(t, "the drain whose second forward failed to end", ended); err != nil {
		t.Fatalf("the drain whose second forward failed reported %v; want none: its last walk had no live holder and stopped at the copy that forward left", err)
	}
	if !slices.Equal(attempted, keys[:2]) {
		t.Fatalf("the first drain attempted %v, want the first two copies %v", attempted, keys[:2])
	}

	var handed []string
	next := harness.config
	next.roleKeepDrains = newRoleKeepGuards()
	next.forwardRole = inlineForward(func(_ string, forwarded contracts.Envelope, _ string, _ time.Duration) error {
		handed = append(handed, forwarded.DedupeKey)
		return nil
	})
	claimRoleWith(t, harness, holder, role, entry)
	if err := drainKeptRole(ctx, next, role, time.Now); err != nil {
		t.Fatalf("the next drain of role %s's kept lane: %v", role, err)
	}
	if !slices.Equal(handed, keys[1:]) {
		t.Fatalf("the next drain handed over %v, want the copy the failed forward never reached and the ones behind it: %v. A message answered 202 kept is never lost", handed, keys[1:])
	}
}

// A drain that ended between its forward and its confirm costs the holder one more copy at most,
// and the stream holds one copy of it on the holder's agent subject. The repeat carries the same
// stable Nats-Msg-Id as the first forward (bus.ForwardMsgID of the forward's dedupe key and the
// agent subject), so the stream's duplicate window collapses the two into the one stored copy the
// holder's session is handed.
//
// The drain's own context is ended inside its forward, after the stream has stored the copy: the
// confirm it would write next reaches nothing, which is the same point in the drain as a listener
// killed there and is deterministic. Nothing released that claim, so the role's next drain takes
// it over once it is past bus.KeptRoleClaimWindow.
func TestADrainThatEndedBetweenItsForwardAndItsConfirmLeavesTheHolderOneStoredCopy(t *testing.T) {
	t.Parallel()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	const (
		role   = "kept-confirm-lost"
		holder = "ses_kept_confirm_lost"
	)
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "kept-confirm-lost-00")
	if _, err := keepRoleMessage(harness.config, role, item, bus.Keep{}); err != nil {
		t.Fatalf("keep the copy; the listener log says why:\n%s", harness.logs.String())
	}
	key := roleForwardDedupePrefix + item.DedupeKey
	entry := session.SessionEntry{MachineID: "test-machine", Port: 1}
	subject := contracts.LegacyAgentSubject(holder)

	ctx := testwait.Context(t)
	claimRoleWith(t, harness, holder, role, entry)
	var handed []string
	record := func(cfg listenerDeliveryHandlerConfig, after func()) roleForwardStart {
		forward := cfg.forwardRole
		return func(ctx context.Context, subject string, forwarded contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
			wait, err := forward(ctx, subject, forwarded, msgID, timeout, keep)
			if err != nil {
				return nil, err
			}
			return func() (bus.StoredAck, error) {
				ack, err := wait()
				handed = append(handed, forwarded.DedupeKey)
				after()
				return ack, err
			}, nil
		}
	}

	dying, cancelDying := context.WithCancel(ctx)
	defer cancelDying()
	lost := harness.config
	lost.forwardRole = record(harness.config, cancelDying)
	if err := drainKeptRole(dying, lost, role, time.Now); err == nil {
		t.Fatalf("the drain that ended after its forward reported no error, so this test no longer reaches the moment it is about")
	}

	past := func() time.Time { return time.Now().Add(roleKeepDrainWindow + time.Minute) }
	next := harness.config
	next.roleKeepDrains = newRoleKeepGuards()
	next.dedupeCache = dedupe.New(10 * time.Minute)
	t.Cleanup(next.dedupeCache.Stop)
	next.attemptCache = dedupe.New(5 * time.Minute)
	t.Cleanup(next.attemptCache.Stop)
	next.forwardRole = record(harness.config, func() {})
	if err := drainKeptRole(ctx, next, role, past); err != nil {
		t.Fatalf("the next drain of role %s's kept lane: %v", role, err)
	}
	if !slices.Equal(handed, []string{key, key}) {
		t.Fatalf("the two drains forwarded %v, want the one copy under %s forwarded once by each: the copy is not lost, and at most one more is sent", handed, key)
	}

	first, err := harness.client.NextStoredMessage(ctx, subject, 1)
	if err != nil {
		t.Fatalf("read the first copy stored on %s: %v", subject, err)
	}
	last, err := harness.client.LastStoredMessage(ctx, subject)
	if err != nil {
		t.Fatalf("read the last copy stored on %s: %v", subject, err)
	}
	if first.Sequence != last.Sequence {
		t.Fatalf("the stream holds copies %d to %d on %s, want the one copy the stable forward id keeps there however often the copy is forwarded", first.Sequence, last.Sequence, subject)
	}
}

// A claim no drain released - what a listener killed between its claim and its forward leaves -
// holds the role's lane until it is past bus.KeptRoleClaimWindow, and after that the copy it
// claimed is forwarded. Those are the two halves of what the claim is for: while the drain that
// wrote it can still be forwarding that copy, no other drain forwards it a second time, and once
// it cannot be, the copy reaches the role's holder rather than nobody.
func TestAClaimNoDrainReleasedHoldsTheLaneUntilItsWindowHasPassed(t *testing.T) {
	t.Parallel()
	harness, _ := heldSessionHarness(t, setupPublishTestClient(t))
	const (
		role   = "kept-claim-abandoned"
		holder = "ses_kept_claim_abandoned"
	)
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "kept-claim-abandoned-00")
	if _, err := keepRoleMessage(harness.config, role, item, bus.Keep{}); err != nil {
		t.Fatalf("keep the copy; the listener log says why:\n%s", harness.logs.String())
	}
	key := roleForwardDedupePrefix + item.DedupeKey

	ctx := testwait.Context(t)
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
	var handed []string
	cfg := harness.config
	cfg.forwardRole = inlineForward(func(_ string, forwarded contracts.Envelope, _ string, _ time.Duration) error {
		handed = append(handed, forwarded.DedupeKey)
		return nil
	})
	held := cfg
	held.clock = clk
	heldCtx, cancelHeld := context.WithCancel(ctx)
	defer cancelHeld()
	ended := startDrain(heldCtx, held, role, clk.Now)
	if end := endedOrClaimPaused(t, clk, ended); !end.paused {
		t.Fatalf("the drain ended (%v) without pausing for the outstanding claim", end.err)
	}
	cancelHeld()
	if err := testwait.Receive(t, "the drain that found the claim outstanding to end", ended); err != nil {
		t.Fatalf("the drain that found the claim outstanding: %v", err)
	}
	if len(handed) != 0 {
		t.Fatalf("a drain forwarded %v while another drain's claim of that copy could still be forwarding it; a kept copy reaches exactly one holder", handed)
	}

	past := func() time.Time { return time.Now().Add(roleKeepDrainWindow + time.Minute) }
	if err := drainKeptRole(ctx, cfg, role, past); err != nil {
		t.Fatalf("the drain that took the abandoned claim over: %v", err)
	}
	if !slices.Equal(handed, []string{key}) {
		t.Fatalf("the drain past the claim's window handed over %v, want the copy under %s the killed drain claimed and never forwarded", handed, key)
	}
}
