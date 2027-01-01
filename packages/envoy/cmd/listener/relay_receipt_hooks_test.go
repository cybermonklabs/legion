//go:build testhooks

package main

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestARetainedProbePublishesItsReceiptWithinTheIncarnationReadBudget(t *testing.T) {
	t.Parallel()
	const holder, role, key = "ses_probe_budget", "probe-budget", "legion-outbox:29"
	rig, fake := newRelayRigUnownedOnFakeClock(t)
	publishing := make(chan context.Context, 1)
	publish := rig.relays.cfg.publishDeadLetter
	var calls atomic.Int32
	rig.relays.cfg.publishDeadLetter = func(ctx context.Context, subject string, item contracts.Envelope, id string) error {
		if calls.Add(1) == 1 {
			publishing <- ctx
			select {
			case <-ctx.Done():
			case <-t.Context().Done():
				return context.Canceled
			}
		}
		return publish(ctx, subject, item, id)
	}
	rig.relays.setOwned(endlessTerm())
	session := startSessionStandIn(t, rig.url, holder, nil)
	rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
	item, header, id := owedFrame(role, receiptDaemon, holder, key, true)
	seq := storeOwed(t, rig, holder, item, header)
	original := session.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{original}, item)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, holder)
	backoff := expireReceiptWaitIntoPause(t, fake, relayPauseFirst)
	fake.Set(backoff)
	probe := session.receive(t, 1)[0]
	if probe.seq != seq || probe.msg.Reply != original.msg.Reply {
		t.Fatalf("want the retained probe of sequence %d on %s, got %d on %s", seq, original.msg.Reply, probe.seq, probe.msg.Reply)
	}

	before := rig.sessionConsumer(t, holder)
	delivery := rig.deps.consumers
	budget := relayRestartCallBudget()
	start := fake.Now()
	deadline := start.Add(budget)
	spend := sync.OnceFunc(func() { fake.Advance(budget / 2) })
	delivery.consumers.SetInfoFault(func(name string) error {
		if name == before.Name {
			spend()
		}
		return nil
	})
	t.Cleanup(func() { delivery.consumers.SetInfoFault(nil) })
	session.reply(probe, bus.RelayReplyDone)
	ctx := testwait.Receive(t, "the validated probe to start its receipt publish", publishing)
	if elapsed := fake.Now().Sub(start); elapsed != budget/2 || lockUsers(&delivery.locks, holder) != 1 {
		t.Fatalf("receipt started after %s, want half of %s spent reading the consumer under the session lock", elapsed, budget)
	}
	fake.Set(deadline.Add(-time.Nanosecond))
	if err := ctx.Err(); err != nil {
		t.Fatalf("receipt publish ended before the probe's %s budget: %v", budget, err)
	}
	armed := fake.Armed()
	fake.Set(deadline)
	if !slices.ContainsFunc(armed, deadline.Equal) && ctx.Err() == nil {
		t.Fatalf("receipt publish still live at the probe's %s deadline after the read spent %s; timers before expiry: %v", budget, budget/2, armed)
	}
	testwait.Receive(t, "the original probe budget to end the receipt publish", ctx.Done())
	if err := ctx.Err(); err != context.DeadlineExceeded {
		t.Fatalf("receipt publish ended with %v, want deadline exceeded", err)
	}
	retryAt := deadline.Add(relayNakDelay)
	fake.AwaitArmedAt(t, "the timed-out receipt's retry delay", retryAt)
	if users := lockUsers(&delivery.locks, holder); users != 0 {
		t.Fatalf("%d callers still hold or wait for the registration lock during receipt retry", users)
	}
	after := rig.sessionConsumer(t, holder)
	requireSameConsumer(t, "the timed-out probe receipt", before, after)
	if after.NumAckPending != 1 || after.AckFloor.Stream >= seq {
		t.Fatalf("the timed-out receipt lost sequence %d: %d pending, floor %d", seq, after.NumAckPending, after.AckFloor.Stream)
	}
	fake.Set(retryAt)
	retry := session.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{retry}, item)
	session.reply(retry, bus.RelayReplyDone)
	awaitAcked(t, rig.consumers, holder, seq)
	requireReceipt(t, rig, item, id, key, holder, role)
}
