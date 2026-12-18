//go:build odatrace

package bus

import (
	"context"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/forcedorder"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// lateBy is how long the two rows below hold the fact a forcedorder wait waits on: past 30 s, so a
// wait that gives up at a fixed 30 s fails them, and the shared wait, which ends only at the test's
// give-up, does not.
const lateBy = 31 * time.Second

// releaseAfter releases hold once lateBy has passed, or at once when ctx ends first.
func releaseAfter(ctx context.Context, holds ...*testnats.Hold) {
	go func() {
		defer func() {
			for _, hold := range holds {
				hold.Release()
			}
		}()
		select {
		case <-ctx.Done():
		case <-time.After(lateBy):
		}
	}()
}

// On R3, forcedorder.Hosts answers a consumer's three hosts once its replica group has formed,
// however late that is. The row holds every member before it applies the consumer's assignment
// (testnats.MetaApply), so no member answers the consumer's info with a leader, and lets them go
// after lateBy.
func TestForcedOrderHostsWaitsForAReplicaGroupThatFormsLate(t *testing.T) {
	// Not parallel: it installs the server's forced-order hook (see the Stores row below).
	const stream, consumer = "HOSTS", "formed"
	servers := forcedorder.Start(t, forcedorder.Topologies[2])
	conn := testnats.Connect(t, servers.URL)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: stream, Subjects: []string{"hosts.>"}, Replicas: 3}); err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	holds := make([]*testnats.Hold, len(servers.Servers))
	for i, srv := range servers.Servers {
		holds[i] = servers.Hooks.Hold(testnats.MetaApply, testnats.OnServer(srv), testnats.Stream(stream), testnats.Consumer(consumer))
	}
	created := make(chan error, 1)
	go func() {
		_, err := js.AddConsumer(stream, &natsgo.ConsumerConfig{Durable: consumer, AckPolicy: natsgo.AckExplicitPolicy})
		created <- err
	}()
	for _, hold := range holds {
		t.Logf("held %s", hold.Reached(t))
	}
	releaseAfter(testwait.Context(t), holds...)
	if hosts := servers.Hosts(t, conn, stream, consumer); len(hosts) != 3 {
		t.Fatalf("Hosts answered %d hosts of %s, want 3", len(hosts), consumer)
	}
	if err := testwait.Receive(t, "the create of "+consumer+" once every member applied it", created); err != nil {
		t.Fatalf("create %s: %v", consumer, err)
	}
}

// On one copy, forcedorder.AwaitStoredFloor returns once the consumer's o.dat holds the ack floor,
// however late its write lands. The row holds the state write that carries the floor at its I/O
// (testnats.WritePreIO) and lets it go after lateBy.
func TestForcedOrderAwaitStoredFloorWaitsForAWriteThatLandsLate(t *testing.T) {
	// Not parallel: it installs the server's forced-order hook (see the Stores row below).
	const stream, consumer = "FLOOR", "floor"
	servers := forcedorder.Start(t, forcedorder.Topologies[0])
	conn := testnats.Connect(t, servers.URL)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: stream, Subjects: []string{"floor.>"}}); err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	for i := range 2 {
		if _, err := js.Publish("floor.m", []byte{byte(i)}); err != nil {
			t.Fatalf("publish %d: %v", i, err)
		}
	}
	if _, err := js.AddConsumer(stream, &natsgo.ConsumerConfig{Durable: consumer, AckPolicy: natsgo.AckExplicitPolicy}); err != nil {
		t.Fatalf("create %s: %v", consumer, err)
	}
	store := servers.Stores(t, conn, stream, consumer)[0]
	hold := servers.Hooks.Hold(testnats.WritePreIO, testnats.OnServer(store.Server), testnats.Consumer(consumer),
		testnats.Where("the write of ack floor 2", func(e testnats.Event) bool { return e.State != nil && e.State.AckFloor.Stream == 2 }))
	sub, err := js.PullSubscribe("floor.m", consumer, natsgo.Bind(stream, consumer))
	if err != nil {
		t.Fatalf("bind %s: %v", consumer, err)
	}
	msgs, err := sub.Fetch(2, natsgo.Context(testwait.Context(t)))
	if err != nil || len(msgs) != 2 {
		t.Fatalf("fetch 2 of %s: %d messages, %v", consumer, len(msgs), err)
	}
	for _, msg := range msgs {
		if err := msg.AckSync(natsgo.Context(testwait.Context(t))); err != nil {
			t.Fatalf("ack: %v", err)
		}
	}
	t.Logf("held %s", hold.Reached(t))
	releaseAfter(testwait.Context(t), hold)
	servers.AwaitStoredFloor(t, conn, stream, consumer, 2)
}

// On R3, forcedorder.Stores answers the store of every host of a consumer, a follower's that loads
// late among them. The row holds one member that does not lead the meta group before it applies the
// consumer's assignment (testnats.MetaApply), so that member loads no store of the consumer, while
// the other two load theirs and answer the create. It lets the held member go once Stores has read
// the consumer's hosts (its consumer info request), so a Stores that reads each host's store once
// finds none on that member and fails.
func TestForcedOrderStoresWaitsForAFollowerThatLoadsItsStoreLate(t *testing.T) {
	// Not parallel: it installs the server's forced-order hook (testnats.Hook, through
	// forcedorder.Start), a process-wide CompareAndSwap that refuses a second test hooking the
	// server at once.
	const stream, consumer = "STORES", "late"
	servers := forcedorder.Start(t, forcedorder.Topologies[2])
	conn := testnats.Connect(t, servers.URL)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: stream, Subjects: []string{"stores.>"}, Replicas: 3}); err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	leader := testwait.Until(t, "a member to lead the meta group", func() (int, bool) {
		i := servers.Cluster.MetaLeader()
		return i, i >= 0
	})
	late := servers.Servers[(leader+1)%len(servers.Servers)]
	hold := servers.Hooks.Hold(testnats.MetaApply, testnats.OnServer(late), testnats.Stream(stream), testnats.Consumer(consumer))
	created := make(chan error, 1)
	go func() {
		_, err := js.AddConsumer(stream, &natsgo.ConsumerConfig{Durable: consumer, AckPolicy: natsgo.AckExplicitPolicy})
		created <- err
	}()
	t.Logf("held %s", hold.Reached(t))
	if err := testwait.Receive(t, "the create of "+consumer+" while one member is held before it applies it", created); err != nil {
		t.Fatalf("create %s: %v", consumer, err)
	}
	for _, srv := range servers.Servers {
		if srv != late {
			servers.Hooks.Await(t, testnats.Point("store.loaded"), testnats.OnServer(srv), testnats.Consumer(consumer))
		}
	}
	if events := servers.Hooks.Events(testnats.Point("store.loaded"), testnats.OnServer(late), testnats.Consumer(consumer)); len(events) != 0 {
		t.Fatalf("the held member %q loaded its store of %s before it applied the assignment: %s", late.Name(), consumer, events[0])
	}

	mark := servers.Hooks.Mark()
	info := "$JS.API.CONSUMER.INFO." + stream + "." + consumer
	ctx := testwait.Context(t)
	released := make(chan struct{})
	go func() {
		defer close(released)
		defer hold.Release()
		for len(servers.Hooks.Events(testnats.ClientPublish, testnats.Subject(info), testnats.After(mark))) == 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Millisecond):
			}
		}
	}()
	stores := servers.Stores(t, conn, stream, consumer)
	<-released
	if len(stores) != 3 {
		t.Fatalf("Stores answered %d stores of %s, want 3: %+v", len(stores), consumer, stores)
	}
	for _, store := range stores {
		if store.Server == late {
			return
		}
	}
	t.Fatalf("Stores answered no store of %s on the late member %q: %+v", consumer, late.Name(), stores)
}
