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

const (
	durableMessages        = 30
	durableAcked           = 20
	durableWindow          = 8 * time.Second
	controlAckWait         = time.Minute
	durableSubject         = "notifications.team.forced-durable"
	durableSelectionStream = "KV_envoy_session_consumers"
)

type durableForcedRig struct {
	*forcedorder.Servers
	client  *bus.Client
	conn    *natsgo.Conn
	durable string
}

func forEachDurableTopology(t *testing.T, row func(t *testing.T, r *durableForcedRig)) {
	t.Helper()
	skipOnARefusedListener(t)
	for _, topo := range forcedorder.Topologies {
		t.Run(topo.Name, func(t *testing.T) { row(t, newDurableForcedRig(t, topo)) })
	}
}

func skipOnARefusedListener(t *testing.T) {
	t.Helper()
	if refusal := natsversion.ListenerRefusal(natsserver.VERSION); refusal != nil {
		_, uri := testnats.Start(t)
		_, err := bus.ConnectSessionConsumers([]string{uri}, 0, nil)
		if err == nil || !strings.Contains(err.Error(), refusal.Error()) {
			t.Fatalf("nats-server %s is refused by natsversion (%v), but the session consumers connected: %v", natsserver.VERSION, refusal, err)
		}
		t.Skipf("the listener refuses nats-server %s at its start, so no durable of it exists to collide: %v", natsserver.VERSION, err)
	}
}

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

func (r *durableForcedRig) sameNameControl(t *testing.T) {
	t.Helper()
	js := r.js(t)
	name := "listener-forced-control-" + id.New()
	published := time.Now()
	seqs := r.publish(t, durableMessages)
	config := &natsgo.ConsumerConfig{Durable: name, DeliverSubject: natsgo.NewInbox(), FilterSubject: durableSubject,
		AckPolicy: natsgo.AckExplicitPolicy, AckWait: controlAckWait, DeliverPolicy: natsgo.DeliverByStartSequencePolicy, OptStartSeq: seqs[0]}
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
	if err := testnats.AwaitReply(t, "control: create "+name+" again", func(wait time.Duration) error {
		_, err := js.AddConsumer(bus.Stream, config, natsgo.MaxWait(wait))
		return err
	}); err != nil {
		t.Fatalf("control: create %s again: %v", name, err)
	}
	r.AwaitNewerWrites(t, mark, bus.Stream, held.Stores)
	r.ReleaseAndLand(t, held)
	r.conn = r.Restart(t, bus.Stream)
	js = r.js(t)
	consumerInfo := func(ctx context.Context) (*natsgo.ConsumerInfo, error) {
		return js.ConsumerInfo(bus.Stream, name, natsgo.Context(ctx))
	}
	reads := testnats.NewReadLimit()
	bounded, cancel := context.WithTimeout(context.Background(), durableWindow)
	loaded, loadedErr := testnats.ReadAgain(bounded, reads, consumerInfo)
	cancel()
	after := make(chan *natsgo.Msg, 4*durableMessages)
	readSub, err := r.conn.ChanSubscribe(config.DeliverSubject, after)
	if err != nil {
		t.Fatalf("control: read %s: %v", name, err)
	}
	defer func() { _ = readSub.Unsubscribe() }()
	var sentAndRead func(received int, windowEnd time.Time) bool
	if loadedErr == nil {
		redelivery := published.Truncate(time.Second).Add(consumerAckWait)
		sentAndRead = func(received int, windowEnd time.Time) bool {
			if !windowEnd.Before(redelivery) {
				return false
			}
			ctx, cancel := context.WithDeadline(context.Background(), windowEnd)
			defer cancel()
			info, err := testnats.ReadWithin(ctx, reads, consumerInfo)
			return err == nil && r.durableLed(info) && sameLeader(loaded, info) && info.NumPending == 0 &&
				info.Delivered.Stream >= seqs[durableMessages-1] && info.Delivered.Consumer == loaded.Delivered.Consumer+uint64(received)
		}
	}
	got := collect(t, after, seqs[durableAcked+1:], sentAndRead)
	if slices.Contains(got, seqs[durableAcked+1]) {
		t.Fatalf("control: the same-name re-creation delivered %v after the restart: the held write did not reach it, so this topology does not reproduce the collision", got)
	}
	t.Logf("control: the same-name re-creation delivered %v after the restart, none of %d..%d", got, seqs[durableAcked+1], seqs[durableMessages-1])
}

func sameLeader(a, b *natsgo.ConsumerInfo) bool {
	if a.Cluster == nil || b.Cluster == nil {
		return a.Cluster == b.Cluster
	}
	if a.Cluster.LeaderSince == nil || b.Cluster.LeaderSince == nil {
		return a.Cluster.Leader == b.Cluster.Leader && a.Cluster.LeaderSince == b.Cluster.LeaderSince
	}
	return a.Cluster.Leader == b.Cluster.Leader && a.Cluster.LeaderSince.Equal(*b.Cluster.LeaderSince)
}

func (r *durableForcedRig) heldDurable(t *testing.T) (string, forcedorder.Held, []uint64) {
	t.Helper()
	msgs := make(chan *natsgo.Msg, 4*durableMessages)
	sub, err := startListenerSubscription(t.Context(), r.client, r.durable, func(msg *natsgo.Msg) { msgs <- msg }, nil)
	if err != nil {
		t.Fatalf("bind %s: %v", r.durable, err)
	}
	physical := forcedDurableName(t, r.client, r.durable)
	seqs := r.publish(t, durableMessages)
	held := r.ackHeld(t, physical, msgs, seqs)
	_ = sub.Unsubscribe()
	return physical, held, seqs
}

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

func (r *durableForcedRig) requireCreatedAgainNew(t *testing.T, physical string, seqs []uint64, received chan *natsgo.Msg, what string) {
	t.Helper()
	again := forcedDurableName(t, r.client, r.durable)
	if again == physical {
		t.Fatalf("%s is named %s, the removed durable's name: want a name of its own", what, again)
	}
	js := r.js(t)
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
	got := collect(t, received, after, nil)
	requireListenerDelivered(t, got, after, what)
	if slices.ContainsFunc(got, func(seq uint64) bool { return slices.Contains(seqs, seq) }) {
		t.Fatalf("%s delivered %v within the window, among them messages of %v, stored before its create", what, got, seqs)
	}
}

func (r *durableForcedRig) durableLed(info *natsgo.ConsumerInfo) bool {
	if r.conn.ConnectedClusterName() == "" {
		return true
	}
	return info.Cluster != nil && info.Cluster.Leader != ""
}

//nolint:paralleltest // The forced-order hook is process-wide and cannot be installed by two tests at once.
func TestForcedOrderAStartAfterTheDurablesRemovalUnderAHeldWriteDeliversEveryMessage(t *testing.T) {
	forEachDurableTopology(t, func(t *testing.T, r *durableForcedRig) {
		r.sameNameControl(t)
		physical, held, seqs := r.heldDurable(t)
		r.RemoveFromOutside(t, r.conn, bus.Stream, physical, testnats.MaxWait(t))
		received := make(chan *natsgo.Msg, 4*durableMessages)
		r.createAfterTheHeldWrite(t, held, func() error {
			_, err := startListenerSubscription(t.Context(), r.client, r.durable, func(msg *natsgo.Msg) { received <- msg }, nil)
			return err
		})
		r.requireCreatedAgainNew(t, physical, seqs, received, "the durable the lease holder created")
	})
}

//nolint:paralleltest // The forced-order hook is process-wide and cannot be installed by two tests at once.
func TestForcedOrderARebuildAfterTheDurablesRemovalUnderAHeldWriteDeliversEveryMessage(t *testing.T) {
	forEachDurableTopology(t, func(t *testing.T, r *durableForcedRig) {
		r.sameNameControl(t)
		original := make(chan *natsgo.Msg, 4*durableMessages)
		replacement := make(chan *natsgo.Msg, 4*durableMessages)
		var physical string
		named := make(chan struct{})
		receiver := newDurableReceiver(durableReceiverOptions{
			client:    r.client,
			consumer:  r.durable,
			undecided: newUndecidedMessages(&firstReadiness{}),
			handle: func(ctx context.Context, msg *natsgo.Msg) {
				meta, err := msg.Metadata()
				if err != nil {
					t.Errorf("read delivery metadata: %v", err)
					return
				}
				select {
				case <-named:
				case <-ctx.Done():
					return
				}
				received := replacement
				if meta.Consumer == physical {
					received = original
				}
				select {
				case received <- msg:
				case <-ctx.Done():
				}
			},
			refused: func(err error) { t.Errorf("the receive loop refused the durable: %v", err) },
			logger:  listenerRigLogger(t, "forced-order receiver"),
			timing:  testReceiveTiming(),
		})
		receiver.Start(nil)
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			receiver.Stop(ctx)
		})
		awaitReceiving(t, receiver, "the receiver to bind the original durable")
		physical = forcedDurableName(t, r.client, r.durable)
		close(named)
		seqs := r.publish(t, durableMessages)
		held := r.ackHeld(t, physical, original, seqs)
		r.RemoveFromOutside(t, r.conn, bus.Stream, physical, testnats.MaxWait(t))
		ctx := t.Context()
		r.createAfterTheHeldWrite(t, held, func() error {
			return rebuildListenerDependencies(ctx, r.client, nil, func() error { return receiver.probe(ctx) }, receiver.resubscribe)
		})
		r.requireCreatedAgainNew(t, physical, seqs, replacement, "the durable the rebuild created")
	})
}

//nolint:paralleltest // The forced-order hook is process-wide and cannot be installed by two tests at once.
func TestForcedOrderAStartAfterAnOutsideRemovalReadsTheDurableOnceTheMetaLeaderAppliedTheRemoval(t *testing.T) {
	skipOnARefusedListener(t)
	r := newDurableForcedRig(t, forcedorder.Topologies[1])
	sub, err := startListenerSubscription(t.Context(), r.client, r.durable, func(msg *natsgo.Msg) { _ = msg.Ack() }, nil)
	if err != nil {
		t.Fatalf("bind %s: %v", r.durable, err)
	}
	physical := forcedDurableName(t, r.client, r.durable)
	_ = sub.Unsubscribe()
	meta, reads := r.HoldTheMetaLeaderBeforeTheRemoval(t, r.conn, bus.Stream, physical)
	r.RemoveFromOutside(t, r.conn, bus.Stream, physical, testnats.MaxWait(t))
	sub, err = startListenerSubscription(t.Context(), r.client, r.durable, func(msg *natsgo.Msg) { _ = msg.Ack() }, nil)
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

func collect(t *testing.T, received chan *natsgo.Msg, until []uint64, ended func(read int, windowEnd time.Time) bool) []uint64 {
	t.Helper()
	var seqs []uint64
	read := 0
	complete := func() bool {
		for _, seq := range until {
			if !slices.Contains(seqs, seq) {
				return false
			}
		}
		return true
	}
	windowEnd := time.Now().Add(durableWindow)
	deadline := time.After(durableWindow)
	var poll <-chan time.Time
	if ended != nil {
		ticker := time.NewTicker(testwait.Poll)
		defer ticker.Stop()
		poll = ticker.C
	}
window:
	for !complete() {
		select {
		case msg := <-received:
			read++
			if meta, err := msg.Metadata(); err == nil {
				seqs = append(seqs, meta.Sequence.Stream)
			}
			_ = msg.Ack()
		case <-poll:
			if ended(read, windowEnd) {
				break window
			}
		case <-deadline:
			break window
		}
	}
	slices.Sort(seqs)
	return slices.Compact(seqs)
}
