//go:build odatrace

package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/forcedorder"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsversion"
)

// The held-write collision at each creation site of the listener's own durable (the plan's first
// forced-order family), on the hooked server (scripts/forced-order.sh), on each of the plan's
// topologies (forcedorder.Topologies): the start's bind and the monitor's rebuild, each after the
// server removed the durable while its state write was held. In the fixed mode the durable is
// created again under its one name, at deliver policy new (ensureFixedDurable), so it delivers none
// of the messages stored before its create, and the late write gives it the removed one's state as
// well: the removed one's messages marked delivered and pending, none of which it delivers within
// the ack wait. In the fresh mode it is created again under a name of its own, which loads none
// of the removed one's state, and at deliver policy new as well (durableNames sets
// consumernames.Config.NativeMissingCurrent), so it delivers every message stored after its
// create and none stored before. Each row runs the raw same-name control first.

const (
	durableMessages = 30
	durableAcked    = 20
	// durableWindow is how long, at most, a row reads what the durable delivers: inside the
	// listener's 60 s ack wait (consumerAckWait), so a message the late state marked pending is not
	// delivered again within it.
	durableWindow = 8 * time.Second
	// durableSubject is a subject of the stream every listener durable filters on.
	durableSubject = "notifications.team.forced-durable"
	// durableSelectionStream is the selection bucket's stream.
	durableSelectionStream = "KV_envoy_session_consumers"
)

// durableForcedRig is hooked servers in a topology, the listener's client in the build's naming
// mode, and a plain connection of the test's own.
type durableForcedRig struct {
	*forcedorder.Servers
	client  *bus.Client
	conn    *natsgo.Conn
	durable string
}

// forEachDurableTopology runs row on each topology. On a nats-server the listener refuses at its
// start (natsversion.Refusal), no durable of it exists to collide: the row confirms the refusal and
// skips itself.
func forEachDurableTopology(t *testing.T, row func(t *testing.T, r *durableForcedRig)) {
	t.Helper()
	skipOnARefusedListener(t)
	for _, topo := range forcedorder.Topologies {
		t.Run(topo.Name, func(t *testing.T) { row(t, newDurableForcedRig(t, topo)) })
	}
}

// skipOnARefusedListener confirms that the listener refuses a nats-server natsversion refuses, and
// skips t there.
func skipOnARefusedListener(t *testing.T) {
	t.Helper()
	if refusal := natsversion.Refusal(natsserver.VERSION); refusal != nil {
		_, uri := testnats.Start(t)
		_, err := bus.ConnectSessionConsumers([]string{uri}, 0, nil)
		if err == nil || !strings.Contains(err.Error(), refusal.Error()) {
			t.Fatalf("nats-server %s is refused by natsversion (%v), but the session consumers connected: %v", natsserver.VERSION, refusal, err)
		}
		t.Skipf("the listener refuses nats-server %s at its start, so no durable of it exists to collide: %v", natsserver.VERSION, err)
	}
}

// newDurableForcedRig starts topo's hooked servers and the rig over them.
func newDurableForcedRig(t *testing.T, topo forcedorder.Topology) *durableForcedRig {
	t.Helper()
	servers := forcedorder.Start(t, topo)
	var urls []string
	for _, srv := range servers.Servers {
		urls = append(urls, srv.URL())
	}
	conn := testnats.Connect(t, servers.URL)
	t.Cleanup(conn.Close)
	client := forcedListenerClient(t, urls, conn, topo.Replicas)
	// No read of the bucket until the meta leader has applied it, which can be after its create
	// answered (testnats.Cluster.AwaitStreamApplied).
	if servers.Cluster != nil {
		servers.Cluster.AwaitStreamApplied(t, natsserver.DEFAULT_GLOBAL_ACCOUNT, durableSelectionStream)
	}
	return &durableForcedRig{Servers: servers, client: client, conn: conn, durable: bus.ListenerDurable("forced-" + id.New())}
}

func (r *durableForcedRig) js(t *testing.T) natsgo.JetStreamContext {
	t.Helper()
	js, err := r.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	return js
}

// publish stores n messages on durableSubject and answers their stream sequences.
func (r *durableForcedRig) publish(t *testing.T, n int) []uint64 {
	t.Helper()
	seqs := make([]uint64, n)
	for i := range seqs {
		ack, err := r.client.JS().Publish(durableSubject, fmt.Appendf(nil, "m%d", i+1))
		if err != nil {
			t.Fatalf("publish message %d: %v", i+1, err)
		}
		seqs[i] = ack.Sequence
	}
	return seqs
}

// ackHeld waits for durableMessages of msgs, acks the first durableAcked, waits for consumer
// name's o.dat to hold that floor on every host, and holds, before its I/O, the write of the next
// ack, which it then sends.
func (r *durableForcedRig) ackHeld(t *testing.T, name string, msgs chan *natsgo.Msg, seqs []uint64) forcedorder.Held {
	t.Helper()
	var got []*natsgo.Msg
	for len(got) < durableMessages {
		select {
		case msg := <-msgs:
			if meta, err := msg.Metadata(); err == nil && meta.Sequence.Stream >= seqs[0] {
				got = append(got, msg)
			} else {
				_ = msg.Ack()
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s delivered %d of %d", name, len(got), durableMessages)
		}
	}
	for _, msg := range got[:durableAcked] {
		if err := msg.AckSync(); err != nil {
			t.Fatal(err)
		}
	}
	r.AwaitStoredFloor(t, r.conn, bus.Stream, name, seqs[durableAcked-1])
	held := r.HoldWrites(t, r.conn, testnats.WritePreIO, bus.Stream, name, seqs[durableAcked])
	if err := got[durableAcked].AckSync(); err != nil {
		t.Fatal(err)
	}
	held.Reached(t)
	return held
}

// sameNameControl is every row's control: a raw push durable whose write of its 21st ack is held is
// deleted and created again under the same name, and after a restart it must deliver none of what
// it was created to deliver within the window (the measured M4): otherwise this topology does not
// reproduce the collision, and no row's pass means anything.
func (r *durableForcedRig) sameNameControl(t *testing.T) {
	t.Helper()
	js := r.js(t)
	name := "listener-forced-control-" + id.New()
	seqs := r.publish(t, durableMessages)
	config := &natsgo.ConsumerConfig{Durable: name, DeliverSubject: natsgo.NewInbox(), FilterSubject: durableSubject,
		AckPolicy: natsgo.AckExplicitPolicy, AckWait: consumerAckWait, DeliverPolicy: natsgo.DeliverByStartSequencePolicy, OptStartSeq: seqs[0]}
	if _, err := js.AddConsumer(bus.Stream, config); err != nil {
		t.Fatalf("control: create %s: %v", name, err)
	}
	msgs := make(chan *natsgo.Msg, 2*durableMessages)
	sub, err := js.ChanSubscribe(durableSubject, msgs, natsgo.Bind(bus.Stream, name), natsgo.ManualAck())
	if err != nil {
		t.Fatalf("control: bind %s: %v", name, err)
	}
	held := r.ackHeld(t, name, msgs, seqs)
	_ = sub.Unsubscribe()
	mark := r.Hooks.Mark()
	if err := js.DeleteConsumer(bus.Stream, name); err != nil {
		t.Fatalf("control: delete %s: %v", name, err)
	}
	config.DeliverSubject = natsgo.NewInbox()
	// On a cluster, no member answers the consumer read AddConsumer sends before its create until
	// the meta leader has applied the delete, and nats.go sends that read once
	// (docs/testing/a-request-after-a-delete-on-a-cluster.md), so the create is sent again while no
	// server answers it.
	if err := testnats.AwaitReply(t, "control: create "+name+" again", func(wait time.Duration) error {
		_, err := js.AddConsumer(bus.Stream, config, natsgo.MaxWait(wait))
		return err
	}); err != nil {
		t.Fatalf("control: create %s again: %v", name, err)
	}
	r.AwaitNewerWrites(t, mark, bus.Stream, held.Stores)
	r.ReleaseAndLand(t, held)
	r.conn = r.Restart(t, bus.Stream)
	after := make(chan *natsgo.Msg, 4*durableMessages)
	readSub, err := r.conn.ChanSubscribe(config.DeliverSubject, after)
	if err != nil {
		t.Fatalf("control: read %s: %v", name, err)
	}
	defer func() { _ = readSub.Unsubscribe() }()
	got := collect(t, after, seqs[durableAcked+1:])
	if slices.Contains(got, seqs[durableAcked+1]) {
		t.Fatalf("control: the same-name re-creation delivered %v after the restart: the held write did not reach it, so this topology does not reproduce the collision", got)
	}
	t.Logf("control: the same-name re-creation delivered %v after the restart, none of %d..%d", got, seqs[durableAcked+1], seqs[durableMessages-1])
}

// heldDurable binds the rig's durable as the listener does, delivers durableMessages of the
// subject to it, acks the first durableAcked, and holds the write of the next ack on every host. It
// answers the physical name, the holds, and the messages' sequences.
func (r *durableForcedRig) heldDurable(t *testing.T) (string, forcedorder.Held, []uint64) {
	t.Helper()
	msgs := make(chan *natsgo.Msg, 4*durableMessages)
	sub, err := startListenerSubscription(t.Context(), r.client, r.durable, func(msg *natsgo.Msg) { msgs <- msg })
	if err != nil {
		t.Fatalf("bind %s: %v", r.durable, err)
	}
	physical := forcedDurableName(t, r.client, r.durable)
	seqs := r.publish(t, durableMessages)
	held := r.ackHeld(t, physical, msgs, seqs)
	_ = sub.Unsubscribe()
	return physical, held, seqs
}

// A listener's durable is a push consumer: it delivers the moment it is created, from the state it
// loaded then, so a row that let it run before a restart would read deliveries the late write never
// touched. Each row therefore holds the replacement's store before it loads any state
// (testnats.StoreCreate) on every host, lets the removed durable's held writes land first, and only
// then lets the replacement load: of the same name, it loads the removed one's state, its ack floor
// and the messages the removed one left unacknowledged marked delivered and pending, none of which
// it delivers within the ack wait; of a fresh name, it loads nothing. A create that answers before
// every host has made the replacement's store created nothing (the server answers a create only once
// it is made, and every host's store is held): a rebuild whose probe read no removal skips its
// create so, and the row fails there at once rather than at the holds' wait.
func (r *durableForcedRig) createAfterTheHeldWrite(t *testing.T, held forcedorder.Held, create func() error) {
	t.Helper()
	loading := r.HoldNewer(testnats.StoreCreate, bus.Stream, held.Stores)
	allHeld := make(chan struct{})
	var unheld atomic.Int32
	unheld.Store(int32(len(loading)))
	for _, hold := range loading {
		testnats.SetOnReached(hold, func() {
			if unheld.Add(-1) == 0 {
				close(allHeld)
			}
		})
	}
	done := make(chan error, 1)
	go func() { done <- create() }()
	select {
	case <-allHeld:
	case err := <-done:
		if err != nil {
			t.Fatalf("the create of the replacement failed before %d of %d hosts had made its store: %v", int32(len(loading))-unheld.Load(), len(loading), err)
		}
		t.Fatalf("the create of the replacement answered success before %d of %d hosts had made its store: nothing was created after the removal", int32(len(loading))-unheld.Load(), len(loading))
	}
	for _, hold := range loading {
		t.Logf("held the replacement's store before it loads: %s", hold.Reached(t))
	}
	r.ReleaseAndLand(t, held)
	for _, hold := range loading {
		hold.Release()
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the create of the replacement: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the create of the replacement did not answer within 30 s of its store's release")
	}
}

// requireListenerDelivered fails t unless got holds every one of want, the messages stored after
// the durable's create: missing one is what the row refuses.
func requireListenerDelivered(t *testing.T, got, want []uint64, what string) {
	t.Helper()
	if len(want) == 0 {
		t.Fatalf("%s: the expected message set is empty, so the row judges nothing", what)
	}
	for _, seq := range want {
		if !slices.Contains(got, seq) {
			t.Fatalf("%s delivered %v within the window; want every one of %v", what, got, want)
		}
	}
}

// requireCreatedAgainNew fails t unless the rig's durable, created again after the server removed
// physical, whose messages were seqs, has a name of its own, was created at deliver policy new with
// nothing of the removed one's state (no message pending or redelivered, its delivered and ack floor
// consumer sequences at 0, and its start past the last of seqs), and delivers to received every
// message stored after its create and none of seqs. A same-name replacement the held write reached
// loads the removed one's consumer sequences and pending messages, which this refuses.
//
// It judges the info its leader answers (durableLed). The rig holds the replacement's store create
// on every host, so a member can still be applying its assignment when the create answers, and on
// nats-server v2.15.1 such a member answers the info with the config alone and every sequence 0
// (jetstream_api.go :5686-5701). The start is the delivered stream sequence: a first leader sets it
// at its selection and a later one reads it from its store, whose ack floor stays 0 until the first
// ack (filestore.go :13795-13808), so the ack floor's stream sequence is no part of it.
func (r *durableForcedRig) requireCreatedAgainNew(t *testing.T, physical string, seqs []uint64, received chan *natsgo.Msg, what string) {
	t.Helper()
	again := forcedDurableName(t, r.client, r.durable)
	if again == physical {
		t.Fatalf("%s is named %s, the removed durable's name: want a name of its own", what, again)
	}
	js := r.js(t)
	// On a cluster, a member that is not the replacement's leader answers nothing for its info
	// while it counts a leader or the election runs (nats-server, jsConsumerInfoRequest), and this
	// wait sends the read again, so each read waits one send's bound (bus.RequestTimeout), not the
	// context's, which waits to the test's deadline.
	info := testwait.Until(t, fmt.Sprintf("%s, %s, to be led", what, again), func() (*natsgo.ConsumerInfo, bool) {
		info, err := js.ConsumerInfo(bus.Stream, again, natsgo.MaxWait(bus.RequestTimeout))
		return info, err == nil && r.durableLed(info)
	})
	last := seqs[len(seqs)-1]
	if info.Config.DeliverPolicy != natsgo.DeliverNewPolicy || info.NumAckPending != 0 || info.NumRedelivered != 0 ||
		info.Delivered.Consumer != 0 || info.AckFloor.Consumer != 0 || info.Delivered.Stream < last {
		t.Fatalf("%s, %s, holds deliver policy %v, %d messages pending, %d redelivered, consumer sequence %d delivered with its ack floor at %d, and its start after stream sequence %d; want deliver policy new (%v), none pending, redelivered or delivered, and its start after %d or later, the last message stored before its create: nothing of the removed %s's state",
			what, again, info.Config.DeliverPolicy, info.NumAckPending, info.NumRedelivered, info.Delivered.Consumer, info.AckFloor.Consumer, info.Delivered.Stream, natsgo.DeliverNewPolicy, last, physical)
	}
	after := r.publish(t, durableMessages)
	got := collect(t, received, after)
	requireListenerDelivered(t, got, after, what)
	if slices.ContainsFunc(got, func(seq uint64) bool { return slices.Contains(seqs, seq) }) {
		t.Fatalf("%s delivered %v within the window, among them messages of %v, stored before its create", what, got, seqs)
	}
}

// durableLed reports whether info, the durable's info as the server the rig's connection reaches
// answers it, shows the durable led. On a cluster the info names the consumer's leader in its
// cluster information, which a member that has not applied the consumer's assignment yet leaves
// out (nats-server v2.15.1 jetstream_api.go :5686-5701). A lone server's consumer has no Raft group
// and no cluster information, and is led once it answers.
func (r *durableForcedRig) durableLed(info *natsgo.ConsumerInfo) bool {
	if r.conn.ConnectedClusterName() == "" {
		return true
	}
	return info.Cluster != nil && info.Cluster.Leader != ""
}

// The monitor's rebuild of a durable the server removed (rebuildListenerDependencies): its probe
// finds the durable gone, the bind creates it again, and the bound wait sees it bound. The removed
// durable's held write must not reach what the rebuild created, which has a name of its own, at
// deliver policy new, and delivers every message stored after its create (requireCreatedAgainNew).
func TestForcedOrderARebuildAfterTheDurablesRemovalUnderAHeldWriteDeliversEveryMessage(t *testing.T) {
	// Not parallel: it installs the server's forced-order hook (testnats.Hook, through
	// forcedorder.Start in forEachDurableTopology), a process-wide CompareAndSwap that refuses a
	// second test hooking the server at once, and holds writes at that hook's hold points
	// (HoldWrites, HoldNewer).
	forEachDurableTopology(t, func(t *testing.T, r *durableForcedRig) {
		r.sameNameControl(t)
		physical, held, seqs := r.heldDurable(t)
		r.RemoveFromOutside(t, r.conn, bus.Stream, physical, testnats.MaxWait(t))
		received := make(chan *natsgo.Msg, 4*durableMessages)
		probe := func() error { return durableProbe(context.Background(), r.client, r.durable) }
		r.createAfterTheHeldWrite(t, held, func() error {
			return rebuildListenerDependencies(context.Background(), r.client, nil, probe, r.durable, func(msg *natsgo.Msg) { received <- msg }, nil)
		})
		r.requireCreatedAgainNew(t, physical, seqs, received, "the durable the rebuild created")
	})
}

// The start's bind (startListenerSubscription, through bindListenerDurable) of a durable the server
// removed while the listener was away: the removed durable's held write must not reach the one the
// start creates, which has a name of its own, at deliver policy new, and delivers every message
// stored after its create (requireCreatedAgainNew).
func TestForcedOrderAStartAfterTheDurablesRemovalUnderAHeldWriteDeliversEveryMessage(t *testing.T) {
	// Not parallel: it installs the server's forced-order hook (testnats.Hook, through
	// forcedorder.Start in forEachDurableTopology), a process-wide CompareAndSwap that refuses a
	// second test hooking the server at once, and holds writes at that hook's hold points
	// (HoldWrites, HoldNewer).
	forEachDurableTopology(t, func(t *testing.T, r *durableForcedRig) {
		r.sameNameControl(t)
		physical, held, seqs := r.heldDurable(t)
		r.RemoveFromOutside(t, r.conn, bus.Stream, physical, testnats.MaxWait(t))
		received := make(chan *natsgo.Msg, 4*durableMessages)
		r.createAfterTheHeldWrite(t, held, func() error {
			_, err := startListenerSubscription(t.Context(), r.client, r.durable, func(msg *natsgo.Msg) { received <- msg })
			return err
		})
		r.requireCreatedAgainNew(t, physical, seqs, received, "the durable the start created")
	})
}

// The Start row's own order, forced on an R1 cluster
// (forcedorder.Servers.HoldTheMetaLeaderBeforeTheRemoval): until the meta leader applies the
// removal no member answers a read of the durable, and the start's read of its current
// (consumernames' Ensure, through durableServer.Info), which it sends once, waits out its whole
// bound. The start after the removal (forcedorder.Servers.RemoveFromOutside) must create the
// durable again under a name of its own. A removal that does not wait for the meta leader to apply it
// fails here every time, with the start's own error.
func TestForcedOrderAStartAfterAnOutsideRemovalReadsTheDurableOnceTheMetaLeaderAppliedTheRemoval(t *testing.T) {
	// Not parallel: it installs the server's forced-order hook (testnats.Hook, through
	// forcedorder.Start in newDurableForcedRig), a process-wide CompareAndSwap that refuses a second
	// test hooking the server at once, and holds the meta leader at that hook's MetaApply.
	skipOnARefusedListener(t)
	r := newDurableForcedRig(t, forcedorder.Topologies[1])
	sub, err := startListenerSubscription(t.Context(), r.client, r.durable, func(msg *natsgo.Msg) { _ = msg.Ack() })
	if err != nil {
		t.Fatalf("bind %s: %v", r.durable, err)
	}
	physical := forcedDurableName(t, r.client, r.durable)
	_ = sub.Unsubscribe()
	meta, reads := r.HoldTheMetaLeaderBeforeTheRemoval(t, r.conn, bus.Stream, physical)
	r.RemoveFromOutside(t, r.conn, bus.Stream, physical, testnats.MaxWait(t))
	sub, err = startListenerSubscription(t.Context(), r.client, r.durable, func(msg *natsgo.Msg) { _ = msg.Ack() })
	if err != nil {
		t.Fatalf("start again: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	again := forcedDurableName(t, r.client, r.durable)
	if again == physical {
		t.Fatalf("the start after the removal bound the removed durable %s", physical)
	}
	if !meta.Released() {
		t.Fatalf("control: the meta leader's API worker took %d reads of %s and its meta layer is still held: the removal was applied before the order this row forces", reads(), physical)
	}
	t.Logf("the meta leader's meta layer was let go at its API worker's second read of %s, of %d in all with the start's; the start created %s", physical, reads(), again)
}

// collect reads what a subscription delivers, acking each, until it has every one of until or
// durableWindow passes, and answers the stream sequences, sorted and once each.
func collect(t *testing.T, received chan *natsgo.Msg, until []uint64) []uint64 {
	t.Helper()
	var seqs []uint64
	complete := func() bool {
		for _, seq := range until {
			if !slices.Contains(seqs, seq) {
				return false
			}
		}
		return true
	}
	deadline := time.After(durableWindow)
	for !complete() {
		select {
		case msg := <-received:
			if meta, err := msg.Metadata(); err == nil {
				seqs = append(seqs, meta.Sequence.Stream)
			}
			_ = msg.Ack()
		case <-deadline:
			slices.Sort(seqs)
			return slices.Compact(seqs)
		}
	}
	slices.Sort(seqs)
	return slices.Compact(seqs)
}
