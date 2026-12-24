package main

import (
	"context"
	"errors"
	"io"
	"slices"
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
	probe := func() error { return durableProbe(context.Background(), r.client, r.durable) }
	if err := rebuildListenerDependencies(context.Background(), r.client, nil, probe, r.durable, func(msg *natsgo.Msg) { _ = msg.Ack() }, nil, nil); err != nil {
		t.Fatalf("rebuild %s: %v", r.durable, err)
	}
}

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

func (s *createSpy) settled(t *testing.T, conn *natsgo.Conn) []string {
	t.Helper()
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	settled := make(chan struct{})
	if err := conn.Barrier(func() { close(settled) }); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the observer to dispatch every CREATE received before the flush", settled)
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.creates...)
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

//nolint:paralleltest // it holds a 50 ms wall-clock bound (createSpy.settled): the spy's callback must record every create the server answered within 50 ms of its flush, which the load of the parallel tests could make it miss.
func TestNoConsumerNameIsCreatedTwice(t *testing.T) {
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
	if info, err := listenerDurable(t.Context(), r.client, r.durable, nil); err != nil || info == nil || info.Name != current {
		t.Fatalf("the start's check read %v, %v; want %s", info, err, current)
	}
	if info, err := durableInfo(ctx, r.client, r.durable); err != nil || info.Name != current {
		t.Fatalf("durableInfo (/healthz's read) read %v, %v; want %s", info, err, current)
	}
	if err := durableProbe(ctx, r.client, r.durable); err != nil {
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

// TestAFreshListenerSettlesAConvertsOpenReplaceOfItsFixedName: a fresh-mode listener whose record
// holds a convert's open replace of its durable's fixed name, with that fixed consumer on the
// server, settles the replace at its start's Ensure: Step 0 reads the fixed name and deletes it on
// the listener's own client (durableServer), closes the replace with the fixed name never retired,
// and the start binds a generation of the durable. The replace comes in two shapes: one published,
// its candidate already the current, whose fixed name Step 0 deletes first (finishFixedDelete); and
// one whose candidate the server never created, which the start retires for a fresh candidate it
// creates and publishes before it deletes the fixed name. The calls on the fixed name leave the
// listener's client running, and a name that is neither the fixed name nor a generation of the
// durable, another machine's fixed name, is still refused. The control is an -overlay of
// listener_durable_names.go whose durableServer sends the fixed name's calls to a cleanup
// connection as it sends a retired generation's (durableConns.cleanup), which refuses the fixed
// name as no generation of the durable: the published replace's start fails at Step 0, and the
// other's leaves the fixed consumer on the server under an open replace, which the bound wait's
// read then fails on.
func TestAFreshListenerSettlesAConvertsOpenReplaceOfItsFixedName(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		published bool
	}{
		{name: "a published replace whose fixed name is still held", published: true},
		{name: "a replace whose candidate the server never created"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newDurableRig(t, consumernames.ModeFresh)
			ctx := context.Background()
			js, err := r.conn.JetStream()
			if err != nil {
				t.Fatal(err)
			}
			fixed := listenerDurableConfig(r.client, r.durable, bus.StreamSubjects())
			fixed.DeliverPolicy = natsgo.DeliverNewPolicy
			if _, err := js.AddConsumer(bus.Stream, &fixed); err != nil {
				t.Fatalf("create the fixed name %s: %v", r.durable, err)
			}
			candidate := r.durable + "~CONVERTEDBYTHECUTOVER0"
			record := consumernames.Record{Start: 1, Op: &consumernames.Op{
				Kind: consumernames.OpReplace, Owner: "converter", Old: r.durable, Candidate: candidate, ReservedAt: time.Now().Add(-time.Hour),
			}}
			if tc.published {
				made := durableCreateConfig(r.client, candidate, r.durable, bus.StreamSubjects())
				made.DeliverPolicy, made.OptStartSeq = natsgo.DeliverByStartSequencePolicy, record.Start
				if _, err := js.AddConsumer(bus.Stream, &made); err != nil {
					t.Fatalf("create the candidate %s: %v", candidate, err)
				}
				record.Current = candidate
			}
			key := consumernames.DurableKey(r.durable)
			if _, err := r.client.SelectionStore().Write(ctx, key, record, 0); err != nil {
				t.Fatal(err)
			}

			r.bind(t)
			if _, err := js.ConsumerInfo(bus.Stream, r.durable); !errors.Is(err, natsgo.ErrConsumerNotFound) {
				t.Fatalf("the fixed name %s after the start read %v, want it deleted", r.durable, err)
			}
			settled, _, err := r.client.SelectionStore().Read(ctx, key)
			if err != nil {
				t.Fatalf("read the record of %s: %v", r.durable, err)
			}
			if settled.Op != nil || !strings.HasPrefix(settled.Current, r.durable+"~") || slices.Contains(settled.Retired, r.durable) {
				t.Fatalf("the record after the start is %+v; want the replace closed, a generation of %s current, and %s never retired", settled, r.durable, r.durable)
			}
			if tc.published && settled.Current != candidate {
				t.Fatalf("the start selected %s, want the published candidate %s", settled.Current, candidate)
			}
			select {
			case <-r.client.Stopped():
				t.Fatal("the calls on the fixed name stopped the listener's client")
			default:
			}

			_, server := durableNames(r.client, r.durable)
			other := bus.ListenerDurable("another-machine")
			if _, err := server.Info(ctx, other); err == nil || !strings.Contains(err.Error(), "is no generation of") {
				t.Fatalf("the info of %s, another machine's fixed name, = %v; want it refused as no generation of %s", other, err, r.durable)
			}
			if deleted, err := server.Delete(ctx, other); deleted || err == nil || !strings.Contains(err.Error(), "is no generation of") {
				t.Fatalf("the delete of %s, another machine's fixed name, = %v; want it refused as no generation of %s", other, err, r.durable)
			}
		})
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
		current := r.current(t)
		if !strings.HasPrefix(current, r.durable+"~") {
			t.Fatalf("the bind selected %q, want a fresh %s~<random>", current, r.durable)
		}
		binds := relayRecordsIn(lines.String(), relayEventBind, nil)
		if len(binds) != 1 {
			t.Fatalf("bind records %v, want one", binds)
		}
		bound := awaitDurableInfo(t, r.client, current, true)
		requireBindRecord(t, log, binds[0], bindBranchNone, bound.Config.DeliverSubject, nil, start, from, to, bindReadStreamInfo)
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
		bound := awaitDurableInfo(t, r.client, current, true)
		requireBindRecord(t, log, binds[0], bindBranchNone, bound.Config.DeliverSubject, unbound, start, from, to, bindReadConsumerInfo)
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
		bound := awaitDurableInfo(t, r.client, current, true)
		requireBindRecord(t, log, binds[0], bindBranchHolder, bound.Config.DeliverSubject, held, start, from, to, bindReadConsumerInfo)
		if at := recordTime(t, binds[0], "read_at"); !at.Before(released) {
			t.Fatalf("the bind record's read_at %s is not the first read's, before the release at %s", at, released)
		}
		if evidence := holder.evidence(); evidence.branch() != bindBranchHolder {
			t.Fatalf("the published evidence %+v judges otherwise than its record", evidence)
		}
	})
}
