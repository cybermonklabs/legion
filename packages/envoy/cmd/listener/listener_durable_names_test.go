package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
	if _, err := consumernames.CreateSessionBucket(testwait.Context(t), conn, bus.ConnRequester{Conn: conn}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
		t.Fatal(err)
	}
	return &durableRig{uri: uri, client: client, conn: conn, durable: bus.ListenerDurable("durable-names-" + id.New())}
}

func (r *durableRig) bind(t *testing.T) *natsgo.Subscription {
	t.Helper()
	return r.bindWith(t, func(msg *natsgo.Msg) { _ = msg.Ack() })
}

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

func (r *durableRig) current(t *testing.T) string {
	t.Helper()
	record, _, err := r.client.SelectionStore().Read(testwait.Context(t), consumernames.DurableKey(r.durable))
	if err != nil {
		t.Fatalf("read the record of %s: %v", r.durable, err)
	}
	return record.Current
}

func (r *durableRig) removeFromOutside(t *testing.T, name string) {
	t.Helper()
	js, err := r.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := js.DeleteConsumer(bus.Stream, name); err != nil {
		t.Fatalf("remove %s: %v", name, err)
	}
}

func (r *durableRig) rebuild(t *testing.T) {
	t.Helper()
	if info, err := listenerDurable(context.Background(), r.client, r.durable); err != nil || info != nil {
		t.Fatalf("the probe's read of %s once it was removed = %v, %v; want no durable", r.durable, info, err)
	}
	r.bind(t)
}

func spyOnCreates(t *testing.T, uri string, publisher *natsgo.Conn) func() []string {
	t.Helper()
	ctx := testwait.Context(t)
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	marker := "test.durable.create." + id.New()
	heard := make(chan *natsgo.Msg, 128)
	for _, subject := range []string{"$JS.API.CONSUMER.CREATE." + bus.Stream + ".>", "$JS.API.CONSUMER.DURABLE.CREATE." + bus.Stream + ".>", marker} {
		if _, err := conn.ChanSubscribe(subject, heard); err != nil {
			t.Fatalf("watch %s: %v", subject, err)
		}
	}
	if err := conn.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	return func() []string {
		t.Helper()
		if err := publisher.Publish(marker, nil); err != nil {
			t.Fatalf("publish the create marker: %v", err)
		}
		var creates []string
		for {
			msg := testwait.Receive(t, "the marker after the durable create requests", heard)
			if msg.Subject == marker {
				return creates
			}
			_, name, _ := strings.Cut(msg.Subject, "."+bus.Stream+".")
			name, _, _ = strings.Cut(name, ".")
			creates = append(creates, name)
		}
	}
}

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

func TestNoConsumerNameIsCreatedTwice(t *testing.T) {
	t.Parallel()
	if twice := createdTwice([]string{"removed", "other", "removed"}, map[string]bool{"removed": true}); twice != "removed" {
		t.Fatalf("control: duplicate-create detection returned %q, want removed", twice)
	}
	if twice := createdTwice([]string{"retained", "retained", "fresh"}, map[string]bool{"fresh": true}); twice != "" {
		t.Fatalf("control: duplicate-create detection returned %q for a name not removed", twice)
	}
	r := newDurableRig(t, consumernames.ModeFresh)
	observed := spyOnCreates(t, r.uri, r.client.Connection())
	r.bind(t)
	removed := map[string]bool{}
	for range 2 {
		name := r.current(t)
		if removed[name] {
			t.Fatalf("the selection record reused removed name %s", name)
		}
		removed[name] = true
		r.removeFromOutside(t, name)
		r.rebuild(t)
	}
	creates := observed()
	if twice := createdTwice(creates, removed); twice != "" {
		t.Fatalf("the fresh mode created %s again after its removal: %v", twice, creates)
	}
	for _, name := range creates {
		if !strings.HasPrefix(name, r.durable+"~") {
			t.Fatalf("the fresh mode created %s, want only %s~<random> names: %v", name, r.durable, creates)
		}
	}
	// Check the names against the selection record so the spy cannot pass by missing a create.
	for name := range removed {
		if !slices.Contains(creates, name) {
			t.Fatalf("the spy heard %v, but missed the create for removed durable %s", creates, name)
		}
	}
	if name := r.current(t); removed[name] || !slices.Contains(creates, name) {
		t.Fatalf("final durable %q must be newly created; removed %v, spy heard %v", name, removed, creates)
	}
}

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
	record, _, err := r.client.SelectionStore().Read(testwait.Context(t), consumernames.DurableKey(r.durable))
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
	sets, complete, err := consumers.SessionConsumerSets(ctx)
	if err != nil || !complete {
		t.Fatalf("list session consumer sets: complete=%t, err=%v", complete, err)
	}
	for sessionID, set := range sets {
		for _, info := range set {
			if info.Name == current {
				t.Fatalf("the session listing took the listener's durable %s for session %s", current, sessionID)
			}
		}
	}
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
