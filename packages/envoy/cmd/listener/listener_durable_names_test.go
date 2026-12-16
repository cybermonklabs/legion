package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// durableRig is a lone server with the stream, a listener client in the given naming mode with
// options (an edge listener's, edgeGrant.connectOptions), the selection bucket with its sentinel
// saying the cutover is done, and a plain connection.
type durableRig struct {
	uri     string
	client  *bus.Client
	conn    *natsgo.Conn
	durable string
}

func newDurableRig(t *testing.T, mode consumernames.Mode, options ...bus.ConnectOption) *durableRig {
	t.Helper()
	_, uri := testnats.Start(t)
	client, err := bus.ConnectOwningStream([]string{uri}, append([]bus.ConnectOption{bus.WithConsumerNames(mode)}, options...)...)
	if err != nil {
		t.Fatalf("connect the listener's client: %v", err)
	}
	t.Cleanup(client.Close)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	if _, err := consumernames.CreateSessionBucket(context.Background(), conn, bus.ConnRequester{Conn: conn}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
		t.Fatal(err)
	}
	return &durableRig{uri: uri, client: client, conn: conn, durable: bus.ListenerDurable("durable-names-" + id.New())}
}

// bind subscribes to the rig's durable as the lease holder's term and resubscribe do, with a
// handler that acks each message (bindWith).
func (r *durableRig) bind(t *testing.T) *natsgo.Subscription {
	t.Helper()
	return r.bindWith(t, func(msg *natsgo.Msg) { _ = msg.Ack() })
}

// bindWith subscribes handler to the rig's durable as the lease holder's term and resubscribe do
// (ensureListenerDurable, startListenerSubscription), and waits for the server to report it bound.
func (r *durableRig) bindWith(t *testing.T, handler natsgo.MsgHandler) *natsgo.Subscription {
	t.Helper()
	sub, err := startListenerSubscription(t.Context(), r.client, r.durable, handler)
	if err != nil {
		t.Fatalf("bind %s: %v", r.durable, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	r.awaitBound(t)
	return sub
}

// awaitBound waits until the server reports the rig's durable push-bound, read as the lease holder
// reads it (listenerDurable).
func (r *durableRig) awaitBound(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the server to report "+r.durable+" bound", func() (string, bool) {
		info, err := listenerDurable(context.Background(), r.client, r.durable)
		if err != nil || info == nil {
			return fmt.Sprintf("read %v, %v", info, err), false
		}
		return fmt.Sprintf("%s push-bound %t", info.Name, info.PushBound), info.PushBound
	})
}

// current is the durable's current as its record names it.
func (r *durableRig) current(t *testing.T) string {
	t.Helper()
	record, _, err := r.client.SelectionStore().Read(context.Background(), consumernames.DurableKey(r.durable))
	if err != nil {
		t.Fatalf("read the record of %s: %v", r.durable, err)
	}
	return record.Current
}

// removeFromOutside deletes consumer name as the server's inactivity removal would.
func (r *durableRig) removeFromOutside(t *testing.T, name string) {
	t.Helper()
	js, err := r.conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if err := js.DeleteConsumer(bus.Stream, name); err != nil {
		t.Fatalf("remove %s: %v", name, err)
	}
}

// rebuild runs the lease holder's path for a durable its probe found gone (durableReceiver.probe,
// resubscribe): the probe's read finds no durable, and the resubscribe creates it again
// (ensureListenerDurable) and subscribes to its deliver subject (bind).
func (r *durableRig) rebuild(t *testing.T) {
	t.Helper()
	if info, err := listenerDurable(context.Background(), r.client, r.durable); err != nil || info != nil {
		t.Fatalf("the probe's read of %s once it was removed = %v, %v; want no durable", r.durable, info, err)
	}
	r.bind(t)
}

// createSpy records the consumer names the server is asked to create on the stream.
type createSpy struct {
	mu      sync.Mutex
	creates []string
}

func spyOnCreates(t *testing.T, uri string) (*createSpy, *natsgo.Conn) {
	t.Helper()
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	spy := &createSpy{}
	sub, err := conn.Subscribe("$JS.API.CONSUMER.>", func(msg *natsgo.Msg) {
		tokens := strings.Split(msg.Subject, ".")
		spy.mu.Lock()
		defer spy.mu.Unlock()
		switch {
		case len(tokens) >= 6 && tokens[3] == "CREATE" && tokens[4] == bus.Stream:
			spy.creates = append(spy.creates, tokens[5])
		case len(tokens) >= 7 && tokens[3] == "DURABLE" && tokens[4] == "CREATE" && tokens[5] == bus.Stream:
			spy.creates = append(spy.creates, tokens[6])
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	return spy, conn
}

// settled is every create name the spy heard, once the spy's own connection flushed and 50 ms more
// passed for the server to route to the spy the creates other connections sent before the call. A
// flush answers for the spy's connection alone, so a create routed later than that is not heard:
// the tests that read the spy run alone, under no load from parallel tests, for that bound.
func (s *createSpy) settled(t *testing.T, conn *natsgo.Conn) []string {
	t.Helper()
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond)
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.creates...)
}

// createdTwice is the first name sent to create a second time with a consumer of it gone between,
// which only a create after a delete or removal can be: nats.go sends the drift correction's update
// as a create too, of a consumer that exists.
func createdTwice(names []string, removed map[string]bool) string {
	seen := map[string]bool{}
	for _, name := range names {
		if seen[name] && removed[name] {
			return name
		}
		seen[name] = true
	}
	return ""
}

// TestNoConsumerNameIsCreatedTwice is the fixed-name spy for the listener's own durable: in the
// fresh mode the lease holder's first subscribe and its rebuild after the server removed the
// durable create a fresh <durable>~<random> each, and never the fixed name. Its control is the
// fixed mode's own rebuild, which the spy sees create the fixed name again after its removal.
func TestNoConsumerNameIsCreatedTwice(t *testing.T) {
	// Not parallel: it holds a 50 ms wall-clock bound (createSpy.settled): the spy's callback must
	// record every create the server answered within 50 ms of its flush, which the load of the
	// parallel tests could make it miss.
	t.Run("control: the fixed mode's rebuild", func(t *testing.T) {
		r := newDurableRig(t, consumernames.ModeFixed)
		spy, spyConn := spyOnCreates(t, r.uri)
		r.bind(t)
		r.removeFromOutside(t, r.durable)
		r.rebuild(t)
		if twice := createdTwice(spy.settled(t, spyConn), map[string]bool{r.durable: true}); twice != r.durable {
			t.Fatalf("the spy saw %q created again after its removal; it cannot see the fixed mode's re-creation of %s", twice, r.durable)
		}
	})
	t.Run("the fresh mode", func(t *testing.T) {
		r := newDurableRig(t, consumernames.ModeFresh)
		spy, spyConn := spyOnCreates(t, r.uri)
		r.bind(t)
		removed := map[string]bool{}
		for range 2 {
			name := r.current(t)
			removed[name] = true
			r.removeFromOutside(t, name)
			r.rebuild(t)
		}
		creates := spy.settled(t, spyConn)
		if twice := createdTwice(creates, removed); twice != "" {
			t.Fatalf("the fresh mode created %s again after its removal: %v", twice, creates)
		}
		for _, name := range creates {
			if name == r.durable || !strings.HasPrefix(name, r.durable+"~") {
				t.Fatalf("the fresh mode created %s, want only %s~<random> names: %v", name, r.durable, creates)
			}
		}
		if len(removed) != 2 || len(creates) < 3 {
			t.Fatalf("the spy heard %v over %d removals: it heard too little to judge", creates, len(removed))
		}
	})
}

// TestAFreshDurableWithNoRecordIsCreatedAtDeliverPolicyNew: in the fresh mode a listener whose
// durable has no record creates it at deliver policy new, as the fixed mode's create does
// (correctListenerDurable): a create happens only for a machine with no durable or one whose durable
// was deleted, so every message the stream stored before it is one this listener never held, and
// its handler never takes one. The first message the handler takes is the one stored after the
// bind. The record saves the sequence after the stream's last at the reservation, the start a
// recovery creates at, though the rig's cutover boundary is 1.
func TestAFreshDurableWithNoRecordIsCreatedAtDeliverPolicyNew(t *testing.T) {
	t.Parallel()
	r := newDurableRig(t, consumernames.ModeFresh)
	store := func(name string) uint64 {
		t.Helper()
		ack, err := r.client.JS().Publish(contracts.LegacyAgentSubject("ses_durable_first_create_"+name), []byte(name))
		if err != nil {
			t.Fatalf("store the message %s: %v", name, err)
		}
		return ack.Sequence
	}
	before := store("before")
	taken := make(chan uint64, 64)
	r.bindWith(t, func(msg *natsgo.Msg) {
		if meta, err := msg.Metadata(); err == nil {
			taken <- meta.Sequence.Stream
		}
		_ = msg.Ack()
	})
	record, _, err := r.client.SelectionStore().Read(context.Background(), consumernames.DurableKey(r.durable))
	if err != nil {
		t.Fatalf("read the record of %s: %v", r.durable, err)
	}
	current := record.Current
	info, err := r.client.JS().ConsumerInfo(bus.Stream, current)
	if err != nil {
		t.Fatalf("read the durable's current %s: %v", current, err)
	}
	if info.Config.DeliverPolicy != natsgo.DeliverNewPolicy {
		t.Errorf("the durable %s with no record was created at deliver policy %s, want \"new\"", current, deliverPolicyName(info.Config.DeliverPolicy))
	}
	if record.Start != before+1 {
		t.Errorf("the record of %s saves start %d, want %d, the sequence after the stream's last at the reservation", r.durable, record.Start, before+1)
	}
	after := store("after")
	if first := testwait.Receive(t, "the durable's handler to take a message", taken); first != after {
		t.Fatalf("the durable's handler first took the message at %d, want %d, the one stored after the bind: the message at %d was stored before the create", first, after, before)
	}
}

// TestEveryReaderFindsTheCurrentName: after the durable was created again under a fresh name, every
// reader of it (listenerDurable, which the start's check and the lease holder's prepare, probe and
// settle hold read through, and /healthz's read through durableInfo) reads the current its record
// names, and the session listing never takes it for a session. The control is a reader of the fixed
// name, which finds nothing: a reader left on it would report the durable gone.
func TestEveryReaderFindsTheCurrentName(t *testing.T) {
	t.Parallel()
	r := newDurableRig(t, consumernames.ModeFresh)
	r.bind(t)
	first := r.current(t)
	r.removeFromOutside(t, first)
	r.rebuild(t)
	current := r.current(t)
	if current == first || !strings.HasPrefix(current, r.durable+"~") {
		t.Fatalf("the rebuild selected %q after %q, want a fresh %s~<random>", current, first, r.durable)
	}
	ctx := context.Background()
	// Control: the fixed name reads as no consumer.
	if _, err := r.client.JS().ConsumerInfo(bus.Stream, r.durable); !errors.Is(err, natsgo.ErrConsumerNotFound) {
		t.Fatalf("the fixed name %s read %v, want no consumer", r.durable, err)
	}
	if info, err := listenerDurable(ctx, r.client, r.durable); err != nil || info == nil || info.Name != current || !info.PushBound {
		t.Fatalf("the lease holder's read %v, %v; want %s, bound", info, err, current)
	}
	if info, err := durableInfo(ctx, r.client, r.durable); err != nil || info.Name != current {
		t.Fatalf("durableInfo (/healthz's read) read %v, %v; want %s", info, err, current)
	}
	consumers, err := bus.ConnectSessionConsumers([]string{r.uri}, 0, nil, bus.WithConsumerNames(consumernames.ModeFresh))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(consumers.Close)
	sets, _, err := consumers.SessionConsumerSets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for sessionID, set := range sets {
		for _, info := range set {
			if info.Name == current {
				t.Fatalf("the session listing took the listener's durable %s for session %s", current, sessionID)
			}
		}
	}
	// Control: a listing by envoy.logical alone holds the durable, so a sweep reading it would take
	// the durable for a session and delete it.
	var byLogical []string
	for name := range r.client.JS().ConsumerNames(bus.Stream) {
		info, err := r.client.JS().ConsumerInfo(bus.Stream, name)
		if err == nil && info.Config.Metadata[consumernames.LogicalMetadataKey] != "" {
			byLogical = append(byLogical, name)
		}
	}
	if !strings.Contains(" "+strings.Join(byLogical, " ")+" ", " "+current+" ") {
		t.Fatalf("a listing by envoy.logical held %v, without the durable %s: the control cannot fail", byLogical, current)
	}
}
