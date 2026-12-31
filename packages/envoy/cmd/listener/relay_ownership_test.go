package main

import (
	"context"
	"errors"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func startRelayingReceiverRig(t *testing.T, uri, machineID, instance string, handle durableHandler) (*receiverRig, *sessionRelays) {
	t.Helper()
	leaseTiming := testLeaseTiming()
	leaseTiming.standbyPoll = 3 * time.Second
	rig := newReceiverRig(t, uri, machineID, instance, handle, testReceiveTiming(), leaseTiming)
	relays := &sessionRelays{
		delivery: &sessionDelivery{},
		logger:   logging.New("relay-ownership " + instance),
	}
	rig.receiver.relays = relays
	rig.lease.now = clocktest.New(time.Now()).Now
	rig.lease.Start(context.Background(), nil)
	rig.receiver.Start(nil)
	return rig, relays
}

// A lease lost between an unbound probe and the resubscribe that follows it leaves the pod not
// relaying: its term is over, and the resubscribe that reports success for a pod with no term
// elects nobody.
func TestALeaseLostBetweenAnUnboundProbeAndTheResubscribeLeavesThePodNotRelaying(t *testing.T) {
	uri := testnats.URL(t)
	const machineID = "box-relay-ownership-lost"
	handle, _ := recordingHandler()
	rig, relays := startRelayingReceiverRig(t, uri, machineID, "pod-a", handle)
	rig.awaitState(t, receiveActive, 10*time.Second)
	waitFor(t, "the pod receiving the durable to own its machine's session relays", relays.owned.Load)

	recreateListenerDurable(t, rig.client, rig.consumer)
	if err := rig.receiver.probe(context.Background()); !errors.Is(err, errDurableUnbound) {
		t.Fatalf("the probe of a recreated durable = %v, want errDurableUnbound", err)
	}

	rig.lease.GiveUp(rig.lease.Status().Term)
	waitFor(t, "pod-a to give the lease up", func() bool { return !rig.lease.Holding() })
	rig.awaitState(t, receiveStandby, 10*time.Second)
	if relays.owned.Load() {
		t.Fatal("the pod goes on relaying after its term ended")
	}

	if err := rig.receiver.resubscribe(context.Background()); err != nil {
		t.Fatalf("the rebuild's resubscribe on a pod with no term = %v, want nil", err)
	}
	probe := func() error { return rig.receiver.probe(context.Background()) }
	if err := rebuildListenerDependencies(context.Background(), rig.client, nil, probe, rig.receiver.resubscribe); err != nil {
		t.Fatalf("the self-health rebuild on a pod with no term: %v", err)
	}
	if relays.owned.Load() {
		t.Fatal("a pod with no term relays its machine's session consumers: it pulls every session's consumer beside the pod that holds the lease, and each ack-floor restart deletes the other's")
	}
}

// An unbound probe inside a live term leaves the holder relaying, whether or not a rebuild
// resubscribes after it: the durable's binding is repaired by the receive loop as well (repair),
// and a rebuild whose probe then finds the durable bound returns without resubscribing. Neither
// says anything about the term, which is what elects this pod.
func TestAnUnboundProbeInsideALiveTermLeavesTheHolderRelaying(t *testing.T) {
	uri := testnats.URL(t)
	const machineID = "box-relay-ownership-live"
	handle, _ := recordingHandler()
	rig, relays := startRelayingReceiverRig(t, uri, machineID, "pod-a", handle)
	rig.awaitState(t, receiveActive, 10*time.Second)
	waitFor(t, "control: the active holder to own its machine's session relays", relays.owned.Load)

	recreateListenerDurable(t, rig.client, rig.consumer)
	if err := rig.receiver.probe(context.Background()); !errors.Is(err, errDurableUnbound) {
		t.Fatalf("the probe of a recreated durable = %v, want errDurableUnbound", err)
	}
	if !relays.owned.Load() {
		t.Fatal("an unbound probe stopped the relays of a pod whose term is running")
	}

	if err := rig.receiver.resubscribe(context.Background()); err != nil {
		t.Fatalf("the repair's resubscribe: %v", err)
	}
	probe := func() error { return rig.receiver.probe(context.Background()) }
	if err := rebuildListenerDependencies(context.Background(), rig.client, nil, probe, rig.receiver.resubscribe); err != nil {
		t.Fatalf("the self-health rebuild of a repaired durable: %v", err)
	}
	if !relays.owned.Load() {
		t.Fatal("the holder relays nothing for the rest of its term after an unbound probe its own repair answered")
	}
	if !rig.lease.Holding() || rig.receiver.report().State != receiveActive {
		t.Fatalf("pod-a is no longer the holder receiving: lease held %v, state %s", rig.lease.Holding(), rig.receiver.report().State)
	}
}

func TestALeaseLossCancelsARebindBeforeItCanRecreateTheDurable(t *testing.T) {
	uri := testnats.URL(t)
	handle, _ := recordingHandler()
	rig, _ := startRelayingReceiverRig(t, uri, "box-rebind-lease-loss", "pod-a", handle)
	rig.awaitState(t, receiveActive, 10*time.Second)
	entered := make(chan struct{}, 1)
	before := observeBeforeBind
	observeBeforeBind = func(ctx context.Context) {
		entered <- struct{}{}
		<-ctx.Done()
	}
	defer func() { observeBeforeBind = before }()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- rig.receiver.resubscribe(ctx) }()
	defer cancel()
	testwait.Receive(t, "the rebind to enter its before-bind barrier", entered)

	rig.lease.GiveUp(rig.lease.Status().Term)
	rig.awaitState(t, receiveStandby, 10*time.Second)
	if err := rig.client.JS().DeleteConsumer(bus.Stream, rig.consumer); err != nil {
		t.Fatalf("delete the old durable while the process is standby: %v", err)
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("the standby's rebind still waits on the monitor instead of its receive term")
	}
	if _, err := rig.client.JS().ConsumerInfo(bus.Stream, rig.consumer); !errors.Is(err, natsgo.ErrConsumerNotFound) {
		t.Fatalf("a cancelled rebind must not create the durable: %v", err)
	}
}

func stepLeaseDown(t *testing.T, kv bus.KeyValue, l *lease) bool {
	t.Helper()
	putLease(t, kv, `{"holder":"pod-d","boot":"00000000000000dd"}`)
	l.step()
	return !l.Holding()
}
