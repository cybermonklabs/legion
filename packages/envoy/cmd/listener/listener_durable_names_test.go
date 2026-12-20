package main

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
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
	if _, err := consumernames.CreateSessionBucket(testwait.Context(t), conn, bus.ConnRequester{Conn: conn}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
		t.Fatal(err)
	}
	return &durableRig{uri: uri, client: client, conn: conn, durable: bus.ListenerDurable("durable-names-" + id.New())}
}

// bind binds the rig's durable as the listener's start and rebuild do, with a handler that acks
// each message (bindWith).
func (r *durableRig) bind(t *testing.T) *natsgo.Subscription {
	t.Helper()
	return r.bindWith(t, func(msg *natsgo.Msg) { _ = msg.Ack() })
}

// bindWith binds the rig's durable with handler as the listener's start and rebuild do, and waits
// for the server to report it bound.
func (r *durableRig) bindWith(t *testing.T, handler natsgo.MsgHandler) *natsgo.Subscription {
	t.Helper()
	sub, err := startListenerSubscription(t.Context(), r.client, r.durable, handler, nil)
	if err != nil {
		t.Fatalf("bind %s: %v", r.durable, err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := awaitDurableBound(context.Background(), clock.Real(), r.client, r.durable, 25*time.Millisecond, 10*time.Second); err != nil {
		t.Fatalf("wait for %s bound: %v", r.durable, err)
	}
	return sub
}

// current is the durable's current as its record names it.
func (r *durableRig) current(t *testing.T) string {
	t.Helper()
	record, _, err := r.client.SelectionStore().Read(testwait.Context(t), consumernames.DurableKey(r.durable))
	if err != nil {
		t.Fatalf("read the record of %s: %v", r.durable, err)
	}
	return record.Current
}

// removeFromOutside deletes consumer name as the server's inactivity removal would.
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

// rebuild runs the monitor's path for a durable its probe found gone: the probe, the create again
// and the bound wait (rebuildListenerDependencies).
func (r *durableRig) rebuild(t *testing.T) {
	t.Helper()
	probe := func() error { return durableProbe(context.Background(), r.client, r.durable, nil) }
	if err := rebuildListenerDependencies(context.Background(), r.client, nil, probe, r.durable, func(msg *natsgo.Msg) { _ = msg.Ack() }, nil, nil); err != nil {
		t.Fatalf("rebuild %s: %v", r.durable, err)
	}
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

// TestNoConsumerNameIsCreatedTwice is the fixed-name spy for the listener's own durable: in the fresh
// mode the start's bind and the monitor's rebuild after the server removed the durable create a fresh
// <durable>~<random> each, and never the fixed name. Its control is the fixed mode's own rebuild, which
// the spy sees create the fixed name again after its removal.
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
// (ensureFixedDurable): a create happens only for a machine with no durable or one whose durable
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

// TestEveryReaderFindsTheCurrentName: after the durable was created again under a fresh name, every
// reader of it (the start's check, the probe, the bound wait, /healthz's read through durableInfo)
// reads the current its record names, and the session listing never takes it for a session. The
// control is a reader of the fixed name, which finds nothing: a reader left on it would report the
// durable gone.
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
	if info, err := listenerDurable(t.Context(), r.client, r.durable, nil); err != nil || info == nil || info.Name != current {
		t.Fatalf("the start's check read %v, %v; want %s", info, err, current)
	}
	if info, err := durableInfo(ctx, r.client, r.durable); err != nil || info.Name != current {
		t.Fatalf("durableInfo (/healthz's read) read %v, %v; want %s", info, err, current)
	}
	if err := durableProbe(ctx, r.client, r.durable, nil); err != nil {
		t.Fatalf("the probe of the bound current = %v, want nil", err)
	}
	if err := awaitDurableBound(ctx, clock.Real(), r.client, r.durable, 25*time.Millisecond, 5*time.Second); err != nil {
		t.Fatalf("the bound wait = %v, want the current bound", err)
	}
	consumers, err := bus.ConnectSessionConsumers([]string{r.uri}, 0, nil, bus.WithConsumerNames(consumernames.ModeFresh))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(consumers.Close)
	sets, err := consumers.SessionConsumerSets(ctx)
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

// In the fresh mode each successful bind writes the record of its judgment from its read of the
// physical current the durable's record names, as the fixed mode's bind does from its read of the
// durable (TestEachSuccessfulBindWritesOneRecordOfItsJudgment): a first bind that created the
// current names none and the time of a stream info answer read after it; one that found the
// current unbound names none, that current's evidence and the time of its consumer info answer;
// and one that first read another process holding the current and bound once it let go names
// holder with that first read's evidence and time. A fresh bind that read nothing for its
// acquisition writes a record with no read time, which requireBindRecord refuses.
func TestEachFreshBindWritesOneRecordOfItsJudgmentFromTheCurrentsRead(t *testing.T) {
	t.Parallel()
	ack := func(msg *natsgo.Msg) { _ = msg.Ack() }
	discard := logging.NewWithWriter("test", io.Discard)
	// heldByOld binds r's durable as another process, an old task of the machine, does, and
	// answers that process's client and the physical current it bound.
	heldByOld := func(t *testing.T, r *durableRig) (*bus.Client, string) {
		t.Helper()
		old, err := bus.ConnectOwningStream([]string{r.uri}, bus.WithConsumerNames(consumernames.ModeFresh))
		if err != nil {
			t.Fatalf("connect the old task: %v", err)
		}
		t.Cleanup(func() { bustest.Close(t, old) })
		if _, err := startListenerSubscription(t.Context(), old, r.durable, ack, nil); err != nil {
			t.Fatalf("bind the durable as the old task: %v", err)
		}
		return old, r.current(t)
	}

	t.Run("a first bind that created the current", func(t *testing.T) {
		t.Parallel()
		r := newDurableRig(t, consumernames.ModeFresh)
		log, lines := newTestRelayLog(t)
		holder := &bindEvidenceHolder{log: log}
		start := serverNow(t, r.client)
		holder.started(start)
		from := serverNow(t, r.client)
		if _, err := bindListenerDurable(testwait.Context(t), clock.Real(), r.client, r.durable, ack, discard, 50*time.Millisecond, 10*time.Second, holder.acquire()); err != nil {
			t.Fatalf("bind: %v", err)
		}
		to := serverNow(t, r.client)
		if current := r.current(t); !strings.HasPrefix(current, r.durable+"~") {
			t.Fatalf("the bind selected %q, want a fresh %s~<random>", current, r.durable)
		}
		binds := relayRecordsIn(lines.String(), relayEventBind, nil)
		if len(binds) != 1 {
			t.Fatalf("bind records %v, want one", binds)
		}
		requireBindRecord(t, log, binds[0], bindBranchNone, r.client.SubSubject(), nil, start, from, to, bindReadStreamInfo)
	})

	t.Run("a first bind that found the current unbound", func(t *testing.T) {
		t.Parallel()
		r := newDurableRig(t, consumernames.ModeFresh)
		old, current := heldByOld(t, r)
		bustest.Close(t, old)
		unbound := awaitDurableInfo(t, r.client, current, false)
		log, lines := newTestRelayLog(t)
		holder := &bindEvidenceHolder{log: log}
		start := serverNow(t, r.client)
		holder.started(start)
		from := serverNow(t, r.client)
		if _, err := bindListenerDurable(testwait.Context(t), clock.Real(), r.client, r.durable, ack, discard, 50*time.Millisecond, 10*time.Second, holder.acquire()); err != nil {
			t.Fatalf("bind: %v", err)
		}
		to := serverNow(t, r.client)
		if again := r.current(t); again != current {
			t.Fatalf("the bind selected %s, want the current %s it found", again, current)
		}
		binds := relayRecordsIn(lines.String(), relayEventBind, nil)
		if len(binds) != 1 {
			t.Fatalf("bind records %v, want one", binds)
		}
		requireBindRecord(t, log, binds[0], bindBranchNone, r.client.SubSubject(), unbound, start, from, to, bindReadConsumerInfo)
	})

	t.Run("a bind that read a holder and bound once it let go", func(t *testing.T) {
		t.Parallel()
		r := newDurableRig(t, consumernames.ModeFresh)
		old, current := heldByOld(t, r)
		held := awaitDurableInfo(t, old, current, true)
		log, lines := newTestRelayLog(t)
		holder := &bindEvidenceHolder{log: log}
		start := serverNow(t, r.client)
		holder.started(start)
		begun := time.Now()
		clk := clocktest.New(begun)
		from := serverNow(t, r.client)
		done := startBindWith(testwait.Context(t), clk, r.client, r.durable, discard, durableBindInterval, durableBindDeadline, holder.acquire())
		awaitBindRetry(t, clk, done, begun.Add(durableBindInterval), "the retry wait after the attempt the old task's binding refused")
		to := serverNow(t, r.client)
		if binds := relayRecordsIn(lines.String(), relayEventBind, nil); len(binds) != 0 {
			t.Fatalf("a failed attempt wrote bind records %v", binds)
		}
		bustest.Close(t, old)
		awaitPushBound(t, r.client, current, false, "the server to release the old task's binding")
		released := serverNow(t, r.client)
		clk.Advance(durableBindInterval)
		if outcome := testwait.Receive(t, "the bind to land at its retry", done); outcome.err != nil {
			t.Fatalf("bind after the old task's exit: %v", outcome.err)
		}
		binds := relayRecordsIn(lines.String(), relayEventBind, nil)
		if len(binds) != 1 {
			t.Fatalf("bind records %v, want one", binds)
		}
		requireBindRecord(t, log, binds[0], bindBranchHolder, r.client.SubSubject(), held, start, from, to, bindReadConsumerInfo)
		if at := recordTime(t, binds[0], "read_at"); !at.Before(released) {
			t.Fatalf("the bind record's read_at %s is not the first read's, before the release at %s", at, released)
		}
		if evidence := holder.evidence(); evidence.branch() != bindBranchHolder {
			t.Fatalf("the published evidence %+v judges otherwise than its record", evidence)
		}
	})
}
