package main

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

type slowReadKV struct {
	natsgo.KeyValue
	ctx   context.Context
	clock *clocktest.Fake
	delay time.Duration
}

func (kv slowReadKV) Get(key string) (natsgo.KeyValueEntry, error) {
	_ = kv.clock.Sleep(kv.ctx, kv.delay)
	return kv.KeyValue.Get(key)
}

func TestTheRoleLaneBoundsItsClaimReadAndItsHoldersSessionReadEachOnItsOwn(t *testing.T) {
	t.Parallel()
	const (
		role   = "slow-reads"
		holder = "ses_slow_reads"
	)
	claimDelay, sessionDelay := roleHolderReadTimeout*3/4, roleHolderReadTimeout/2
	start := time.Now()
	clk := clocktest.New(start)
	harness, held := heldSessionHarness(t, setupPublishTestClient(t))
	harness.sessions.StopWatch()
	storeSessionHeartbeat(t, harness.client, holder, held.Now())
	if _, _, err := harness.registry.SetRole(holder, "test-machine", role, false); err != nil {
		t.Fatalf("claim role %s for %s: %v", role, holder, err)
	}
	setRegistryRoleKV(t, harness.registry, slowReadKV{KeyValue: registryRoleKV(t, harness.registry), ctx: t.Context(), clock: clk, delay: claimDelay})
	swapSessionBucket(t, nil, harness.sessions, func(kv natsgo.KeyValue) natsgo.KeyValue {
		return slowReadKV{KeyValue: kv, ctx: t.Context(), clock: clk, delay: sessionDelay}
	})
	forwards := make(chan string, 4)
	cfg := harness.config
	cfg.clock = clk
	cfg.forwardRole = inlineForward(func(subject string, _ contracts.Envelope, _ string, _ time.Duration) error {
		forwards <- subject
		return nil
	})
	cfg = wireTestRoleForwarder(t, cfg)
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "slow-reads-delivery")
	probe, err := harness.client.Conn.SubscribeSync(bus.ExceptionTopicPrefix + item.Topic)
	if err != nil {
		t.Fatalf("subscribe the exception probe: %v", err)
	}
	t.Cleanup(func() { _ = probe.Unsubscribe() })
	if err := harness.client.Conn.Flush(); err != nil {
		t.Fatalf("flush the exception probe: %v", err)
	}

	data := marshalListenerEnvelope(t, item)
	delivered := make(chan struct{})
	go func() {
		defer close(delivered)
		coreNATSDeliveryHandler(cfg)(&natsgo.Msg{Subject: item.Topic, Data: data})
	}()

	claimAnswers := start.Add(claimDelay)
	armed := clk.AwaitArmedAt(t, "the claim read's slow bucket, answering three quarters of the way to the read's bound", claimAnswers)
	if bound := start.Add(roleHolderReadTimeout); !slices.Contains(armed, bound) {
		t.Fatalf("the claim read waits in its slow bucket with no bound at %s armed on the lane's clock (armed: %v), so the case does not hold", bound, armed)
	}
	clk.Advance(claimDelay)

	sessionAnswers := claimAnswers.Add(sessionDelay)
	armed = clk.AwaitArmedAt(t, "the holder's session read's slow bucket, answering half way to the read's bound", sessionAnswers)
	if bound := claimAnswers.Add(roleHolderReadTimeout); !slices.Contains(armed, bound) {
		t.Fatalf("the session read, begun after the claim read answered %s in, waits in its slow bucket with no bound of its own at %s on the lane's clock (armed: %v): it is bounded by what the claim read left of one bound",
			claimDelay, bound, armed)
	}
	clk.Advance(sessionDelay)

	testwait.Receive(t, "the role lane's delivery to return once both reads answered", delivered)
	cfg.roleForwards.settled(t)
	select {
	case subject := <-forwards:
		if want := contracts.LegacyAgentSubject(holder); subject != want {
			t.Fatalf("the role message was forwarded to %s, want %s", subject, want)
		}
	default:
		t.Fatalf("the role message reached no holder: a claim read that answered after %s left the session read less than its own %s bound:\n%s",
			claimDelay, roleHolderReadTimeout, harness.logs.String())
	}
	noException(t, probe)
	assertNothingKept(t, harness.client, role)
}
