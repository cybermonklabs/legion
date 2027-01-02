package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
)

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
	next.forwardRole = record(harness.config, func() {})
	if err := drainKeptRole(ctx, next, role, past); err != nil {
		t.Fatalf("the next drain of role %s's kept lane: %v", role, err)
	}
	if !slices.Equal(handed, []string{key}) {
		t.Fatalf("the two drains forwarded %v, want the one copy under %s forwarded by the first drain alone: the ledger settled it delivered, so the next drain passes it over", handed, key)
	}
	if head, err := readKeptLaneHead(ctx, harness.client, keptLane{role: role}); err != nil || head.left {
		t.Fatalf("role %s's kept lane after the next drain: copies left %v (%v), want none: the copy the ledger settled is passed over, not left on the lane", role, head.left, err)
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

func TestAClaimNoDrainReleasedHoldsTheLaneUntilItsWindowHasPassed(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct{ last, behind time.Duration }{
		"one claim": {},
		"another claim before the first one's window has passed": {last: 45 * time.Second},
		"a claim that a clock ahead of the listener's wrote":     {behind: 2 * bus.KeptRoleClaimWindow},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			last := row.last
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
			claim := func(after uint64) uint64 {
				t.Helper()
				body := []byte(fmt.Sprintf(`{"kept":0,"claiming":%d}`, stored.Sequence))
				at, err := harness.client.PublishCursorAt(ctx, bus.KeptRoleCursorSubject(role), body, after)
				if err != nil {
					t.Fatalf("write the claim role %s's killed drain left: %v", role, err)
				}
				return at
			}
			claimed := claim(0)
			sleeps := clocktest.New(time.Now())
			met := sleeps.Now()
			var claimedLater atomic.Int64
			sinceClaim := func() time.Time { return sleeps.Now().Add(-row.behind - time.Duration(claimedLater.Load())) }

			claimRoleWith(t, harness, holder, role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
			handed := make(chan string, 1)
			cfg := harness.config
			cfg.clock = clocktest.TimeoutsAtGiveUp(t, sleeps)
			cfg.forwardRole = inlineForward(func(_ string, forwarded contracts.Envelope, _ string, _ time.Duration) error {
				handed <- forwarded.DedupeKey
				return nil
			})
			ended := startDrain(ctx, cfg, role, sinceClaim)
			var first time.Duration
			stands := last + row.behind + bus.KeptRoleClaimWindow
			for sleeps.Now().Sub(met) < stands {
				wakes, end := endedOrAsleep(t, sleeps, ended)
				passed := sleeps.Now().Sub(met)
				if !end.paused {
					t.Fatalf("the drain ended (%v) %s after it met another drain's claim, which stands until %s", end.err, passed, stands)
				}
				if len(handed) != 0 {
					t.Fatalf("a drain forwarded %s while another drain's claim of that copy could still be forwarding it; a kept copy reaches exactly one holder", <-handed)
				}
				first = cmp.Or(first, wakes.Sub(met))
				if later := time.Duration(claimedLater.Load()); later != last && wakes.Sub(met) > last {
					sleeps.Advance(last - passed)
					claimed = claim(claimed)
					claimedLater.Store(int64(last))
				}
				sleeps.Advance(wakes.Sub(sleeps.Now()))
			}
			if first > 2*time.Second {
				t.Fatalf("the drain that met another drain's claim looked again after %s, and most claims end within milliseconds", first)
			}
			if err := testwait.Receive(t, "the drain that took the abandoned claim over to end", ended); err != nil {
				t.Fatalf("the drain that took the abandoned claim over: %v", err)
			}
			if passed, bound := sleeps.Now().Sub(met), stands+roleKeepDrainRetryCap; passed > bound {
				t.Fatalf("the drain took the claim over after %s, want it within %s", passed, bound)
			}
			if got := testwait.Receive(t, "the copy that the killed drain claimed and never forwarded", handed); got != key {
				t.Fatalf("the drain past the claim's window handed over %s, want %s", got, key)
			}
		})
	}
}
