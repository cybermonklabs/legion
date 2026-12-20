package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/censusstate"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/servicedurables"
)

// The state table of the floor counting (docs/architecture.md, "Service durables", "The census
// bucket"): each row runs the listener's floor counter (floorCounter) over a real NATS server, with
// durables the row makes and acknowledges on as their programs would, and the floor checkpoint of
// the census store. A row's counters are the census holders of the row, each with its connections,
// census store and series of its own; the row drives each through one read of the consumer list at
// a time (floorHolder.read), as the census's list tick runs it once the listener holds the count.

const (
	// floorWake is a filtered durable named as the daemon's are, floorWakeSubject its filter and
	// floorOtherSubject a subject it does not match.
	floorWake         = "legion-go-acme-wake"
	floorWakeSubject  = "notifications.team.floor-wake"
	floorOtherSubject = "notifications.team.floor-other"
	// floorUnlisted is a durable outside the list in code, which counts as other.
	floorUnlisted = "floor-unlisted"
)

// floorWakeValue is floorWake's value of the `durable` label.
var floorWakeValue = servicedurables.Label(floorWake)

// floorCountRig is a row's own view of one server's notification stream, its durables and the floor
// checkpoint, on connections of its own.
type floorCountRig struct {
	ctx    context.Context
	url    string
	js     jetstream.JetStream
	stream jetstream.Stream
	// admin is the row's own census store, which reads the checkpoint from the bucket's leader.
	admin *censusstate.Store
}

// newFloorCountRig is the rig on the test's account of the shared server.
func newFloorCountRig(t *testing.T) *floorCountRig {
	t.Helper()
	return floorRigAt(t, testnats.URL(t))
}

// floorRigAt is the rig on the server at url, whose notification stream it makes.
func floorRigAt(t *testing.T, url string) *floorCountRig {
	t.Helper()
	ctx := testwait.Context(t)
	client, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1), answeredRequests(t))
	if err != nil {
		t.Fatalf("make the notification stream: %v", err)
	}
	t.Cleanup(client.Close)
	js, err := jetstream.New(testnats.Connect(t, url), testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	stream := testwait.Until(t, "the notification stream to exist", func() (jetstream.Stream, bool) {
		stream, err := js.Stream(ctx, bus.Stream)
		return stream, err == nil
	})
	return &floorCountRig{ctx: ctx, url: url, js: js, stream: stream, admin: openCensusStore(t, ctx, url)}
}

// store stores one message on subject and answers its stream sequence.
func (r *floorCountRig) store(t *testing.T, subject string) uint64 {
	t.Helper()
	ack, err := r.js.Publish(r.ctx, subject, []byte("floor"))
	if err != nil {
		t.Fatalf("store a message on %s: %v", subject, err)
	}
	return ack.Sequence
}

// storeN stores n messages on subject and answers their sequences.
func (r *floorCountRig) storeN(t *testing.T, subject string, n int) []uint64 {
	t.Helper()
	sequences := make([]uint64, n)
	for i := range sequences {
		sequences[i] = r.store(t, subject)
	}
	return sequences
}

// deleted removes each of sequences from inside the stream.
func (r *floorCountRig) deleted(t *testing.T, sequences ...uint64) {
	t.Helper()
	for _, sequence := range sequences {
		if err := r.stream.DeleteMsg(r.ctx, sequence); err != nil {
			t.Fatalf("delete the stored message %d: %v", sequence, err)
		}
	}
}

// floorConsumer is one durable a row made, which the row pulls and acknowledges on as its program
// would.
type floorConsumer struct {
	rig      *floorCountRig
	name     string
	config   jetstream.ConsumerConfig
	consumer jetstream.Consumer
	// delivered holds each message the row's pulls were handed and have not settled.
	delivered map[uint64]jetstream.Msg
}

// durable makes a durable named name on the stream, filtered on filters (none: the whole stream),
// acknowledged explicitly, with what options change.
func (r *floorCountRig) durable(t *testing.T, name string, filters []string, options ...func(*jetstream.ConsumerConfig)) *floorConsumer {
	t.Helper()
	config := jetstream.ConsumerConfig{Durable: name, AckPolicy: jetstream.AckExplicitPolicy, AckWait: time.Hour}
	if len(filters) == 1 {
		config.FilterSubject = filters[0]
	} else {
		config.FilterSubjects = filters
	}
	for _, option := range options {
		option(&config)
	}
	c := &floorConsumer{rig: r, name: name, config: config, delivered: map[uint64]jetstream.Msg{}}
	c.make(t)
	return c
}

// make creates the durable at its configuration.
func (c *floorConsumer) make(t *testing.T) {
	t.Helper()
	consumer, err := c.rig.js.CreateConsumer(c.rig.ctx, bus.Stream, c.config)
	if err != nil {
		t.Fatalf("make the durable %s: %v", c.name, err)
	}
	c.consumer, c.delivered = consumer, map[uint64]jetstream.Msg{}
}

// remade deletes the durable and makes it again to start at start: a new generation, with its own
// Created, whose floor is start less 1.
func (c *floorConsumer) remade(t *testing.T, start uint64) {
	t.Helper()
	before := c.consumer.CachedInfo().Created
	if err := c.rig.js.DeleteConsumer(c.rig.ctx, bus.Stream, c.name); err != nil {
		t.Fatalf("delete the durable %s: %v", c.name, err)
	}
	c.config.DeliverPolicy, c.config.OptStartSeq = jetstream.DeliverByStartSequencePolicy, start
	c.make(t)
	if created := c.consumer.CachedInfo().Created; created.Equal(before) {
		t.Fatalf("UNKNOWN: the durable %s made again carries the old Created %s", c.name, created)
	}
}

// take pulls until the durable has handed over each of sequences.
func (c *floorConsumer) take(t *testing.T, sequences ...uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the durable %s to hand over %v", c.name, sequences), func() (string, bool) {
		if !slices.ContainsFunc(sequences, func(sequence uint64) bool { return c.delivered[sequence] == nil }) {
			return "", true
		}
		batch, err := c.consumer.Fetch(len(sequences), jetstream.FetchMaxWait(time.Second))
		if err != nil {
			return err.Error(), false
		}
		for msg := range batch.Messages() {
			metadata, err := msg.Metadata()
			if err != nil {
				t.Fatalf("read the metadata of a message %s handed over: %v", c.name, err)
			}
			c.delivered[metadata.Sequence.Stream] = msg
		}
		return fmt.Sprintf("handed over %v", slices.Sorted(maps.Keys(c.delivered))), !slices.ContainsFunc(sequences, func(sequence uint64) bool { return c.delivered[sequence] == nil })
	})
}

// acked acknowledges each of sequences, as its program would, once the server confirms each.
func (c *floorConsumer) acked(t *testing.T, sequences ...uint64) {
	t.Helper()
	c.take(t, sequences...)
	for _, sequence := range sequences {
		if err := c.delivered[sequence].DoubleAck(c.rig.ctx); err != nil {
			t.Fatalf("acknowledge %d on %s: %v", sequence, c.name, err)
		}
		delete(c.delivered, sequence)
	}
}

// floor is the durable's acknowledgement floor, as the server reports it.
func (c *floorConsumer) floor(t *testing.T) uint64 {
	t.Helper()
	info, err := c.consumer.Info(c.rig.ctx)
	if err != nil {
		t.Fatalf("read the durable %s: %v", c.name, err)
	}
	return info.AckFloor.Stream
}

// awaitFloor waits until the server reports the durable's floor at want.
func (c *floorConsumer) awaitFloor(t *testing.T, want uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the durable %s's floor to reach %d", c.name, want), func() (uint64, bool) {
		floor := c.floor(t)
		return floor, floor == want
	})
}

// checkpoint reads the floor checkpoint from the bucket's leader and its state, and fails where
// the bucket holds none.
func (r *floorCountRig) checkpoint(t *testing.T) (censusstate.FloorRead, *floorState) {
	t.Helper()
	read, err := r.admin.ReadFloor(r.ctx)
	if err != nil || read.Record == nil {
		t.Fatalf("read the floor checkpoint: %+v, %v; want a checkpoint", read, err)
	}
	state, err := decodeFloorState(read.Record.State)
	if err != nil {
		t.Fatalf("read the floor checkpoint's state: %v", err)
	}
	return read, state
}

// floorGate is a hold a row armed on one floor boundary of a holder: the holder's next reach of it
// waits until the row opens it.
type floorGate struct {
	boundary string
	reached  chan observedFloor
	released chan struct{}
	once     sync.Once
}

// await waits until the holder waits at the gate, and answers its report there.
func (g *floorGate) await(t *testing.T) observedFloor {
	t.Helper()
	return testwait.Receive(t, "the floor counter to reach "+g.boundary, g.reached)
}

// open lets the holder go on.
func (g *floorGate) open() { g.once.Do(func() { close(g.released) }) }

// floorEvent is one floor boundary a holder passed, with its report.
type floorEvent struct {
	boundary string
	floor    observedFloor
}

// floorHolder is one census holder of a row: a floor counter with its connections, census store
// and series of its own, and the pin id it counts under.
type floorHolder struct {
	name      string
	pin       string
	counter   *floorCounter
	met       *metrics.Registry
	store     *censusstate.Store
	consumers *bus.SessionConsumers
	logs      *cmdtest.LockedBuffer

	mu sync.Mutex
	// events is every floor boundary the counter passed, in order.
	events []floorEvent
	gates  map[string]*floorGate
}

// floorHolderConfig is how a row's holder is built.
type floorHolderConfig struct {
	storeURL         string
	bound, readBound int
	requestWait      time.Duration
}

type floorHolderOption func(*floorHolderConfig)

// boundedAt sets the holder's pending bound.
func boundedAt(bound int) floorHolderOption {
	return func(cfg *floorHolderConfig) { cfg.bound = bound }
}

// readingAtMost sets the most stream sequences one read of the holder spans.
func readingAtMost(sequences int) floorHolderOption {
	return func(cfg *floorHolderConfig) { cfg.readBound = sequences }
}

// floorStoreThrough has the holder's census store connect through url, a relay of the row's.
func floorStoreThrough(url string) floorHolderOption {
	return func(cfg *floorHolderConfig) { cfg.storeURL = url }
}

// floorRequestsWithin bounds each request of the holder's counter at wait.
func floorRequestsWithin(wait time.Duration) floorHolderOption {
	return func(cfg *floorHolderConfig) { cfg.requestWait = wait }
}

// holder builds the census holder name of the row, which counts under the pin id name.
func (r *floorCountRig) holder(t *testing.T, name string, options ...floorHolderOption) *floorHolder {
	t.Helper()
	cfg := floorHolderConfig{storeURL: r.url, bound: floorPendingBound, readBound: floorReadBound, requestWait: untilGiveUp(t)}
	for _, option := range options {
		option(&cfg)
	}
	consumers, err := bus.ConnectSessionConsumers([]string{r.url}, 0, nil, heldClient(t)...)
	if err != nil {
		t.Fatalf("connect %s's session-consumer connection: %v", name, err)
	}
	t.Cleanup(consumers.Close)
	client, err := bus.Connect([]string{r.url}, bus.WithName("floor-"+name), answeredRequests(t))
	if err != nil {
		t.Fatalf("connect %s's client: %v", name, err)
	}
	t.Cleanup(client.Close)
	h := &floorHolder{name: name, pin: "pin-" + name, met: metrics.New(), consumers: consumers, logs: &cmdtest.LockedBuffer{}, gates: map[string]*floorGate{}}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the floor counter %s logged:\n%s", name, h.logs.String())
		}
	})
	h.store = openCensusStore(t, r.ctx, cfg.storeURL)
	h.counter = newFloorCounter(floorConfig{store: h.store, consumers: consumers, client: client,
		logger: logging.NewWithWriter("floor-"+name, h.logs), bound: cfg.bound, readBound: cfg.readBound, requestWait: cfg.requestWait})
	h.counter.series = registerFloorSeries(h.met, h.store)
	h.counter.observe = h.observe
	return h
}

// observe is the counter's report of a boundary: it records the event, and waits at a gate the row
// armed on the boundary.
func (h *floorHolder) observe(ctx context.Context, boundary string, floor observedFloor) {
	h.mu.Lock()
	h.events = append(h.events, floorEvent{boundary: boundary, floor: floor})
	gate := h.gates[boundary]
	delete(h.gates, boundary)
	h.mu.Unlock()
	if gate == nil {
		return
	}
	gate.reached <- floor
	select {
	case <-gate.released:
	case <-ctx.Done():
	}
}

// hold arms a gate on the holder's next reach of boundary.
func (h *floorHolder) hold(boundary string) *floorGate {
	gate := &floorGate{boundary: boundary, reached: make(chan observedFloor, 1), released: make(chan struct{})}
	h.mu.Lock()
	h.gates[boundary] = gate
	h.mu.Unlock()
	return gate
}

// passed is every floor boundary the holder passed since the first from of them.
func (h *floorHolder) passed(from int) []floorEvent {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.events[from:])
}

// passes is how many floor boundaries the holder has passed.
func (h *floorHolder) passes() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.events)
}

// list is one read of the stream's consumer list on the holder's connection.
func (h *floorHolder) list(t *testing.T) bus.ConsumerList {
	t.Helper()
	list, err := h.consumers.ListConsumers(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the consumer list: %v", err)
	}
	return list
}

// read is one read of the consumer list by the holder, which holds the count.
func (h *floorHolder) read(t *testing.T) {
	t.Helper()
	h.readList(t, h.list(t))
}

// readSelected is read with the selection records read beside the list, as the census's list tick
// reads them (bus.SessionConsumers.ReadSelections).
func (h *floorHolder) readSelected(t *testing.T) {
	t.Helper()
	list := h.list(t)
	list.Selections = h.consumers.ReadSelections(testwait.Context(t), list, nil)
	h.readList(t, list)
}

// readList is the holder's floor counting at list, a list read the row may have changed.
func (h *floorHolder) readList(t *testing.T, list bus.ConsumerList) {
	t.Helper()
	h.counter.count(testwait.Context(t), h.pin, list)
}

// readAsync is read in a goroutine of its own, which a row holds at a gate: done closes once the
// read ends, or the gate kills it.
func (h *floorHolder) readAsync(t *testing.T) <-chan struct{} {
	t.Helper()
	list := h.list(t)
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.counter.count(testwait.Context(t), h.pin, list)
	}()
	return done
}

// sample is the sample of series the holder serves, and whether it serves one.
func (h *floorHolder) sample(t *testing.T, series string) (float64, bool) {
	t.Helper()
	name, _, _ := strings.Cut(series, "{")
	return listenertest.SampleOf(t, string(h.met.Text(name)), series)
}

// floorPassedSeries is the floor-passed series of value.
func floorPassedSeries(value string) string {
	return fmt.Sprintf("%s{durable=%q}", floorPassedMetric, value)
}

// floorUncountedSeries is the uncounted series of value and reason.
func floorUncountedSeries(value, reason string) string {
	return fmt.Sprintf("%s{durable=%q,reason=%q}", floorUncountedMetric, value, reason)
}

// floorPositionSeries is the position series of value.
func floorPositionSeries(value string) string {
	return fmt.Sprintf("%s{durable=%q}", floorPositionMetric, value)
}

// served fails unless the holder serves want as series.
func (h *floorHolder) served(t *testing.T, what, series string, want uint64) {
	t.Helper()
	if got, ok := h.sample(t, series); !ok || got != float64(want) {
		t.Fatalf("%s: %s serves %s as %v (served: %t), want %d", what, h.name, series, got, ok, want)
	}
}

// requireCounted fails unless state holds value's floor-passed total at passed and its uncounted
// totals at uncounted, every reason it leaves out at 0.
func requireCounted(t *testing.T, what string, state *floorState, value string, passed uint64, uncounted map[string]uint64) {
	t.Helper()
	got := map[string]uint64{}
	for reason, n := range state.Uncounted[value] {
		if n != 0 {
			got[reason] = n
		}
	}
	want := map[string]uint64{}
	for reason, n := range uncounted {
		if n != 0 {
			want[reason] = n
		}
	}
	if state.FloorPassed[value] != passed || !maps.Equal(got, want) {
		t.Fatalf("%s: the checkpoint counts %d floor passed and uncounted %v for %s, want %d and %v", what, state.FloorPassed[value], got, value, passed, want)
	}
}

// requireDurable fails unless state tracks name at frontier and floor, holding pending.
func requireDurable(t *testing.T, what string, state *floorState, name string, frontier, floor uint64, pending []uint64) {
	t.Helper()
	durable := state.Durables[name]
	if durable == nil {
		t.Fatalf("%s: the checkpoint tracks no durable %s: %+v", what, name, state.Durables)
	}
	if durable.Frontier != frontier || durable.Floor != floor || !slices.Equal(durable.Pending, pending) {
		t.Fatalf("%s: the checkpoint tracks %s at frontier %d and floor %d with %v pending, want frontier %d, floor %d and %v pending",
			what, name, durable.Frontier, durable.Floor, []uint64(durable.Pending), frontier, floor, pending)
	}
}

// requireCountedSpans fails unless state tracks the durable name with spans counted.
func requireCountedSpans(t *testing.T, what string, state *floorState, name string, spans floorSpans) {
	t.Helper()
	if durable := state.Durables[name]; durable == nil || !slices.Equal(durable.Counted, spans) {
		t.Fatalf("%s: the checkpoint tracks %s with counted spans %+v, want %+v", what, name, state.Durables[name], spans)
	}
}

// requireHeldWithin fails unless the durables of state hold at most bound together, pending
// sequences and spans of counted sequences.
func requireHeldWithin(t *testing.T, what string, state *floorState, bound int) {
	t.Helper()
	if held := state.held(); held > bound {
		t.Fatalf("%s: the checkpoint's durables hold %d pending sequences and counted spans, past the bound %d", what, held, bound)
	}
}

// F1. A durable the first list read finds, with no checkpoint state, takes its generation, its
// filter and its current floor as its baseline: no acknowledgement made before counts.
func TestAFirstFloorReadSetsABaseline(t *testing.T) {
	t.Parallel()
	rig := newFloorCountRig(t)
	wake := rig.durable(t, floorWake, []string{floorWakeSubject})
	stored := rig.storeN(t, floorWakeSubject, 3)
	wake.acked(t, stored[0], stored[1])
	wake.awaitFloor(t, stored[1])

	a := rig.holder(t, "a")
	a.read(t)
	_, state := rig.checkpoint(t)
	requireDurable(t, "after the first read", state, floorWake, stored[1], stored[1], stored[2:])
	if durable := state.Durables[floorWake]; !durable.Created.Equal(wake.consumer.CachedInfo().Created) || !slices.Equal(durable.Filters, []string{floorWakeSubject}) {
		t.Fatalf("the checkpoint tracks %s at Created %s with filters %v, want Created %s and filter %s", floorWake, durable.Created, durable.Filters, wake.consumer.CachedInfo().Created, floorWakeSubject)
	}
	requireCounted(t, "after the first read", state, floorWakeValue, 0, nil)
	a.served(t, "after the first read", floorPassedSeries(floorWakeValue), 0)
}

// F2. While an earlier matching message is held, the floor stays below it, and the later matching
// messages acknowledged above it grow nothing.
func TestAHeldMessageKeepsTheFloorCountWhileLaterOnesAreAcknowledged(t *testing.T) {
	t.Parallel()
	rig := newFloorCountRig(t)
	wake := rig.durable(t, floorWake, []string{floorWakeSubject})
	a := rig.holder(t, "a")
	a.read(t)
	stored := rig.storeN(t, floorWakeSubject, 4)
	a.read(t)
	wake.take(t, stored[0])
	wake.acked(t, stored[1:]...)
	a.read(t)

	_, state := rig.checkpoint(t)
	requireCounted(t, "with the first message held", state, floorWakeValue, 0, nil)
	requireDurable(t, "with the first message held", state, floorWake, 0, 0, stored)
	a.served(t, "with the first message held", floorPassedSeries(floorWakeValue), 0)
}

// F3. Once the held message is acknowledged, the floor passes the whole interval, which counts each
// of its matching messages once, and a later read counts none of them again.
func TestAReleasedFloorCountsOnlyItsMatchingMessages(t *testing.T) {
	t.Parallel()
	rig := newFloorCountRig(t)
	wake := rig.durable(t, floorWake, []string{floorWakeSubject})
	a := rig.holder(t, "a")
	a.read(t)
	stored := rig.storeN(t, floorWakeSubject, 4)
	a.read(t)
	wake.take(t, stored[0])
	wake.acked(t, stored[1:]...)
	a.read(t)
	wake.acked(t, stored[0])
	wake.awaitFloor(t, stored[3])
	a.read(t)

	_, state := rig.checkpoint(t)
	requireCounted(t, "once the held message is acknowledged", state, floorWakeValue, 4, nil)
	requireDurable(t, "once the held message is acknowledged", state, floorWake, stored[3], stored[3], nil)
	a.served(t, "once the held message is acknowledged", floorPassedSeries(floorWakeValue), 4)
	a.read(t)
	_, again := rig.checkpoint(t)
	requireCounted(t, "after a later read", again, floorWakeValue, 4, nil)
}

// F4. Messages a filtered durable does not match interleave the interval its floor passes: none of
// them counts for it, while a durable with no filter counts every one, under other.
func TestANonmatchingSequenceDoesNotCountForAFilteredDurable(t *testing.T) {
	t.Parallel()
	rig := newFloorCountRig(t)
	wake := rig.durable(t, floorWake, []string{floorWakeSubject})
	unlisted := rig.durable(t, floorUnlisted, nil)
	a := rig.holder(t, "a")
	a.read(t)
	var matching, all []uint64
	for range 3 {
		m := rig.store(t, floorWakeSubject)
		o := rig.store(t, floorOtherSubject)
		matching, all = append(matching, m), append(all, m, o)
	}
	a.read(t)
	wake.acked(t, matching...)
	unlisted.acked(t, all...)
	wake.awaitFloor(t, matching[2])
	unlisted.awaitFloor(t, all[5])
	a.read(t)

	_, state := rig.checkpoint(t)
	requireCounted(t, "the filtered durable", state, floorWakeValue, 3, nil)
	requireCounted(t, "the durable with no filter", state, metrics.Other, 6, nil)
	a.served(t, "the filtered durable", floorPassedSeries(floorWakeValue), 3)
	a.served(t, "the durable with no filter", floorPassedSeries(metrics.Other), 6)
}

// F5. A durable whose Created changed since the committed generation is a durable made again: the
// matching messages between the old generation's frontier and the new one's first floor count as
// recreated, by the old filter, never as floor passed, and the new generation counts from its
// first floor on.
func TestARecreatedDurableCountsItsUnseenIntervalUncounted(t *testing.T) {
	t.Parallel()
	rig := newFloorCountRig(t)
	wake := rig.durable(t, floorWake, []string{floorWakeSubject})
	a := rig.holder(t, "a")
	a.read(t)
	stored := rig.storeN(t, floorWakeSubject, 3)
	other := rig.store(t, floorOtherSubject)
	later := rig.store(t, floorWakeSubject)
	a.read(t)
	wake.acked(t, stored...)
	wake.remade(t, other+1)
	a.read(t)

	_, state := rig.checkpoint(t)
	requireCounted(t, "after the durable was made again", state, floorWakeValue, 0, map[string]uint64{floorUncountedRecreated: 3})
	requireDurable(t, "after the durable was made again", state, floorWake, other, other, []uint64{later})
	if created := state.Durables[floorWake].Created; !created.Equal(wake.consumer.CachedInfo().Created) {
		t.Fatalf("the checkpoint tracks %s at Created %s, want the new generation's %s", floorWake, created, wake.consumer.CachedInfo().Created)
	}
	wake.acked(t, later)
	wake.awaitFloor(t, later)
	a.read(t)
	_, state = rig.checkpoint(t)
	requireCounted(t, "after the new generation acknowledged", state, floorWakeValue, 1, map[string]uint64{floorUncountedRecreated: 3})
	a.served(t, "after the new generation acknowledged", floorUncountedSeries(floorWakeValue, floorUncountedRecreated), 3)
}

// A sequence above the replacement's first floor that the old generation read, and that the stream
// removes before the read that meets the replacement, is one no floor passed and no read hands
// over: it counts once as unread where it may match. With the old filter, that is a message the old
// generation held pending, and not one it read and found unmatched; with a filter that matches
// more, it is every such sequence, whose match the holder cannot know. A hole the old generation
// already counted as unread when it read past it counts in neither case again. The replacement's
// floor passes them later and counts none of them again.
func TestARemovedSequenceAboveARecreatedDurablesFirstFloorCountsUnread(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		what, filter string
		unread       uint64
	}{
		{"made again with its filter", floorWakeSubject, 2},
		{"made again with a filter that matches more", "notifications.team.>", 3},
	} {
		t.Run(row.what, func(t *testing.T) {
			t.Parallel()
			rig := newFloorCountRig(t)
			wake := rig.durable(t, floorWake, []string{floorWakeSubject})
			a := rig.holder(t, "a")
			a.read(t)
			stored := rig.storeN(t, floorWakeSubject, 3)
			other := rig.store(t, floorOtherSubject)
			pending := rig.store(t, floorWakeSubject)
			hole := rig.store(t, floorWakeSubject)
			unmatched := rig.store(t, floorOtherSubject)
			last := rig.store(t, floorWakeSubject)
			rig.deleted(t, hole)
			a.read(t)
			_, state := rig.checkpoint(t)
			requireCounted(t, "at the read that met the hole", state, floorWakeValue, 0, map[string]uint64{floorUncountedUnread: 1})
			wake.acked(t, stored...)
			wake.config.FilterSubject = row.filter
			wake.remade(t, other+1)
			rig.deleted(t, pending, unmatched)
			a.read(t)

			uncounted := map[string]uint64{floorUncountedRecreated: 3, floorUncountedUnread: row.unread}
			_, state = rig.checkpoint(t)
			requireCounted(t, "at the read that met the durable made again", state, floorWakeValue, 0, uncounted)
			requireDurable(t, "at the read that met the durable made again", state, floorWake, other, other, []uint64{last})
			wake.acked(t, last)
			wake.awaitFloor(t, last)
			a.read(t)
			_, state = rig.checkpoint(t)
			requireCounted(t, "once the new generation's floor passed the removed sequences", state, floorWakeValue, 1, uncounted)
			a.served(t, "once the new generation's floor passed the removed sequences", floorUncountedSeries(floorWakeValue, floorUncountedUnread), row.unread)
		})
	}
}

// floorLostWarning is the message of the WARN a wider replacement made below its old frontier logs
// for the holes it cannot count.
const floorLostWarning = "floor counting: a replacement made below its old frontier, whose filters match more than the old ones, meets holes it cannot count"

// A durable made again with its first floor below the old generation's frontier: between the two,
// the old generation counted every stored sequence its filter matched and every hole it read past,
// so the replacement counts there only a stored sequence its filter matches and the old one did
// not. A sequence only the wider filter matches that the stream removed after the old read cannot
// be told from a hole the old generation counted, so it counts nowhere, and one WARN says so.
func TestAReplacementBelowTheOldFrontierCountsEachSequenceOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		what, filter      string
		hole, removeOther bool
		passed, unread    uint64
		warnings          int
	}{
		{what: "the same filter", filter: floorWakeSubject, passed: 2},
		{what: "the same filter over a hole the old generation counted", filter: floorWakeSubject, hole: true, passed: 2, unread: 1},
		{what: "a filter that matches more", filter: "notifications.team.>", passed: 3},
		{what: "a filter that matches more, its new match removed after the old read", filter: "notifications.team.>", removeOther: true, passed: 2, warnings: 1},
	} {
		t.Run(row.what, func(t *testing.T) {
			t.Parallel()
			rig := newFloorCountRig(t)
			wake := rig.durable(t, floorWake, []string{floorWakeSubject})
			a := rig.holder(t, "a")
			a.read(t)
			first := rig.store(t, floorWakeSubject)
			other := rig.store(t, floorOtherSubject)
			if row.hole {
				rig.deleted(t, rig.store(t, floorWakeSubject))
			}
			second := rig.store(t, floorWakeSubject)
			a.read(t)
			wake.acked(t, first, second)
			wake.awaitFloor(t, second)
			a.read(t)
			old := map[string]uint64{floorUncountedUnread: row.unread}
			_, state := rig.checkpoint(t)
			requireCounted(t, "once the old generation's floor passed its messages", state, floorWakeValue, 2, old)

			wake.config.FilterSubject = row.filter
			wake.remade(t, first)
			delivered := []uint64{first, second}
			if row.removeOther {
				rig.deleted(t, other)
			} else if row.filter != floorWakeSubject {
				delivered = []uint64{first, other, second}
			}
			a.read(t)
			wake.acked(t, delivered...)
			wake.awaitFloor(t, second)
			a.read(t)
			_, state = rig.checkpoint(t)
			requireCounted(t, "once the replacement's floor passed them", state, floorWakeValue, row.passed, old)
			if durable := state.Durables[floorWake]; durable.Below != nil {
				t.Fatalf("the replacement keeps the old generation %+v after it observed past its frontier %d", durable.Below, second)
			}
			if lines := a.logs.Lines(floorLostWarning); strings.Count(lines, "\n") != row.warnings {
				t.Fatalf("the counter logged %q, want %d WARNs of the holes it cannot count", lines, row.warnings)
			} else if row.warnings > 0 && (!strings.Contains(lines, fmt.Sprintf(`"first":%d`, other)) || !strings.Contains(lines, `"holes":1`)) {
				t.Fatalf("the WARN %q does not name the hole %d and its count", lines, other)
			}
		})
	}
}

// A replacement whose first floor lies below the durable's starting floor: nothing at or below
// that starting floor was read for the durable, so there the replacement counts as a first read
// does, a matching stored sequence once as floor passed and a hole once as unread.
func TestAReplacementBelowTheOldStartingFloorCountsItAsAFirstRead(t *testing.T) {
	t.Parallel()
	rig := newFloorCountRig(t)
	wake := rig.durable(t, floorWake, []string{floorWakeSubject})
	stored := rig.storeN(t, floorWakeSubject, 5)
	rig.deleted(t, stored[3])
	wake.acked(t, stored[0], stored[1], stored[2], stored[4])
	wake.awaitFloor(t, stored[4])
	a := rig.holder(t, "a")
	a.read(t)
	later := rig.store(t, floorWakeSubject)
	a.read(t)
	wake.acked(t, later)
	wake.awaitFloor(t, later)
	a.read(t)
	_, state := rig.checkpoint(t)
	requireCounted(t, "once the old generation's floor passed its one message", state, floorWakeValue, 1, nil)
	if start := state.Durables[floorWake].Start; start != stored[4] {
		t.Fatalf("the checkpoint keeps the durable's starting floor %d, want %d", start, stored[4])
	}

	wake.remade(t, stored[1])
	a.read(t)
	wake.acked(t, stored[1], stored[2], stored[4], later)
	wake.awaitFloor(t, later)
	a.read(t)
	_, state = rig.checkpoint(t)
	requireCounted(t, "once the replacement's floor passed them", state, floorWakeValue, 4, map[string]uint64{floorUncountedUnread: 1})
}

// The durable's starting floor holds across its generations: a replacement takes the lower of it
// and its own first floor, so a later replacement made below the earlier one's first floor counts
// nothing an earlier generation counted, whether that one was made below its old frontier or above
// it, where the gap between counted as recreated.
func TestAReplacementCountsNothingAnEarlierGenerationCounted(t *testing.T) {
	t.Parallel()
	t.Run("made below its frontier, then below the first replacement's floor", func(t *testing.T) {
		t.Parallel()
		rig := newFloorCountRig(t)
		wake := rig.durable(t, floorWake, []string{floorWakeSubject})
		stored := rig.storeN(t, floorWakeSubject, 1)
		wake.acked(t, stored[0])
		wake.awaitFloor(t, stored[0])
		a := rig.holder(t, "a")
		a.read(t)
		stored = append(stored, rig.storeN(t, floorWakeSubject, 4)...)
		wake.acked(t, stored[1:]...)
		wake.awaitFloor(t, stored[4])
		a.read(t)
		wake.remade(t, stored[3])
		a.read(t)
		stored = append(stored, rig.storeN(t, floorWakeSubject, 2)...)
		wake.acked(t, stored[3:]...)
		wake.awaitFloor(t, stored[6])
		a.read(t)
		_, state := rig.checkpoint(t)
		requireCounted(t, "once the first replacement's floor passed its messages", state, floorWakeValue, 6, nil)

		wake.remade(t, stored[2])
		a.read(t)
		wake.acked(t, stored[2:]...)
		wake.awaitFloor(t, stored[6])
		a.read(t)
		_, state = rig.checkpoint(t)
		requireCounted(t, "once the second replacement's floor passed them", state, floorWakeValue, 6, nil)
	})
	t.Run("made above its frontier, then below the first replacement's floor", func(t *testing.T) {
		t.Parallel()
		rig := newFloorCountRig(t)
		wake := rig.durable(t, floorWake, []string{floorWakeSubject})
		a := rig.holder(t, "a")
		a.read(t)
		stored := rig.storeN(t, floorWakeSubject, 3)
		a.read(t)
		wake.acked(t, stored...)
		wake.awaitFloor(t, stored[2])
		a.read(t)
		stored = append(stored, rig.storeN(t, floorWakeSubject, 2)...)
		wake.remade(t, stored[4]+1)
		a.read(t)
		stored = append(stored, rig.store(t, floorWakeSubject))
		wake.acked(t, stored[5])
		wake.awaitFloor(t, stored[5])
		a.read(t)
		counted := map[string]uint64{floorUncountedRecreated: 2}
		_, state := rig.checkpoint(t)
		requireCounted(t, "once the first replacement's floor passed its message", state, floorWakeValue, 4, counted)

		wake.remade(t, stored[4])
		a.read(t)
		wake.acked(t, stored[4:]...)
		wake.awaitFloor(t, stored[5])
		a.read(t)
		_, state = rig.checkpoint(t)
		requireCounted(t, "once the second replacement's floor passed them", state, floorWakeValue, 4, counted)
	})
}

// A retiring read that the read bound cuts short moves Observed back to where it stopped, under a
// hole the old generation counted as unread when it read past it: the next read meets that hole
// above Observed and counts it no more.
func TestAHoleAboveARetiringReadCutShortCountsOnce(t *testing.T) {
	t.Parallel()
	rig := newFloorCountRig(t)
	wake := rig.durable(t, floorWake, []string{floorWakeSubject})
	a := rig.holder(t, "a", readingAtMost(3))
	a.read(t)
	stored := rig.storeN(t, floorWakeSubject, 6)
	hole := stored[4]
	rig.deleted(t, hole)
	a.read(t)
	a.read(t)
	_, state := rig.checkpoint(t)
	requireCounted(t, "once the old generation read past the hole", state, floorWakeValue, 0, map[string]uint64{floorUncountedUnread: 1})

	wake.config.FilterSubject = "notifications.team.>"
	wake.remade(t, stored[0])
	a.read(t)
	if _, state = rig.checkpoint(t); state.Durables[floorWake].Observed != stored[2] {
		t.Fatalf("the retiring read observed through %d, want the read bound to stop it at %d", state.Durables[floorWake].Observed, stored[2])
	}
	a.read(t)
	_, state = rig.checkpoint(t)
	requireCounted(t, "once the replacement read past the hole", state, floorWakeValue, 0, map[string]uint64{floorUncountedUnread: 1})

	kept := slices.DeleteFunc(slices.Clone(stored), func(sequence uint64) bool { return sequence == hole })
	wake.acked(t, kept...)
	wake.awaitFloor(t, stored[5])
	a.read(t)
	a.read(t)
	_, state = rig.checkpoint(t)
	requireCounted(t, "once the replacement's floor passed them all", state, floorWakeValue, uint64(len(kept)), map[string]uint64{floorUncountedUnread: 1})
}

// A pending sequence the bound evicted counts once, as bound: when the stream removes it and a
// replacement whose filter matches more meets it as a hole, it is no unread hole, and when the
// replacement reads one the stream still holds, it observes it no more.
func TestASequenceTheBoundEvictedCountsOnceAcrossAReplacement(t *testing.T) {
	t.Parallel()
	rig := newFloorCountRig(t)
	wake := rig.durable(t, floorWake, []string{floorWakeSubject})
	a := rig.holder(t, "a", boundedAt(2))
	a.read(t)
	stored := rig.storeN(t, floorWakeSubject, 3)
	a.read(t)
	_, state := rig.checkpoint(t)
	requireCounted(t, "past the bound", state, floorWakeValue, 0, map[string]uint64{floorUncountedBound: 2})
	requireDurable(t, "past the bound", state, floorWake, 0, 0, stored[2:])
	requireCountedSpans(t, "past the bound", state, floorWake, floorSpans{{First: stored[0], Last: stored[1]}})

	wake.config.FilterSubject = "notifications.team.>"
	wake.remade(t, stored[0])
	rig.deleted(t, stored[0])
	a.read(t)
	_, state = rig.checkpoint(t)
	requireCounted(t, "at the read that met the replacement", state, floorWakeValue, 0, map[string]uint64{floorUncountedBound: 2})
	requireDurable(t, "at the read that met the replacement", state, floorWake, 0, 0, stored[2:])

	wake.acked(t, stored[1:]...)
	wake.awaitFloor(t, stored[2])
	a.read(t)
	_, state = rig.checkpoint(t)
	requireCounted(t, "once the replacement's floor passed them", state, floorWakeValue, 1, map[string]uint64{floorUncountedBound: 2})
}

// The pending bound is shared by every durable, so another durable's floor can free room before a
// replacement's read: a sequence the bound evicted that the stream still holds is then not closed
// again in that read, and only the replacement's own skip keeps it from counting a second time.
func TestASequenceTheBoundEvictedCountsOnceWhenTheTableHasRoomAgain(t *testing.T) {
	t.Parallel()
	rig := newFloorCountRig(t)
	const freeing = "legion-go-acme-github"
	wake := rig.durable(t, floorWake, []string{floorWakeSubject})
	github := rig.durable(t, freeing, []string{floorOtherSubject})
	a := rig.holder(t, "a", boundedAt(4))
	a.read(t)
	other := rig.storeN(t, floorOtherSubject, 2)
	stored := rig.storeN(t, floorWakeSubject, 3)
	a.read(t)
	_, state := rig.checkpoint(t)
	requireCounted(t, "past the bound", state, floorWakeValue, 0, map[string]uint64{floorUncountedBound: 2})
	requireCountedSpans(t, "past the bound", state, floorWake, floorSpans{{First: stored[0], Last: stored[1]}})

	github.acked(t, other...)
	github.awaitFloor(t, other[1])
	a.read(t)
	wake.remade(t, stored[0])
	a.read(t)
	_, state = rig.checkpoint(t)
	requireDurable(t, "at the read that met the replacement", state, floorWake, stored[0]-1, stored[0]-1, stored[2:])

	wake.acked(t, stored...)
	wake.awaitFloor(t, stored[2])
	a.read(t)
	_, state = rig.checkpoint(t)
	requireCounted(t, "once the replacement's floor passed them", state, floorWakeValue, 1, map[string]uint64{floorUncountedBound: 2})
}

// Past the bound, a durable whose filter matches every other sequence gives up its oldest pending
// sequences, and where one joins no span of counted sequences its two lowest spans close into one:
// the gap between them counts once as bound, though it did not match, so a gap sequence a
// replacement's wider filter matches is counted, once, even after the stream removed it. What the
// durable keeps stays within the bound, and no later read counts the gap again.
func TestPastTheBoundAClosedGapCountsOnceAsBound(t *testing.T) {
	t.Parallel()
	rig := newFloorCountRig(t)
	wake := rig.durable(t, floorWake, []string{floorWakeSubject})
	a := rig.holder(t, "a", boundedAt(3))
	a.read(t)
	var stored []uint64
	for range 3 {
		stored = append(stored, rig.store(t, floorWakeSubject), rig.store(t, floorOtherSubject))
	}
	stored = append(stored, rig.store(t, floorWakeSubject))
	a.read(t)
	_, state := rig.checkpoint(t)
	requireCounted(t, "past the bound", state, floorWakeValue, 0, map[string]uint64{floorUncountedBound: 3})
	requireDurable(t, "past the bound", state, floorWake, 0, 0, []uint64{stored[4], stored[6]})
	requireCountedSpans(t, "past the bound", state, floorWake, floorSpans{{First: stored[0], Last: stored[2]}})
	requireHeldWithin(t, "past the bound", state, 3)

	wake.config.FilterSubject = "notifications.team.>"
	wake.remade(t, stored[0])
	rig.deleted(t, stored[1])
	a.read(t)
	_, state = rig.checkpoint(t)
	requireCounted(t, "at the read that met the replacement", state, floorWakeValue, 0, map[string]uint64{floorUncountedBound: 5})
	requireDurable(t, "at the read that met the replacement", state, floorWake, 0, 0, stored[5:])
	requireHeldWithin(t, "at the read that met the replacement", state, 3)

	kept := slices.DeleteFunc(slices.Clone(stored), func(sequence uint64) bool { return sequence == stored[1] })
	wake.acked(t, kept...)
	wake.awaitFloor(t, stored[6])
	a.read(t)
	_, state = rig.checkpoint(t)
	requireCounted(t, "once the replacement's floor passed them all", state, floorWakeValue, 2, map[string]uint64{floorUncountedBound: 5})
	a.read(t)
	_, state = rig.checkpoint(t)
	requireCounted(t, "after a later read", state, floorWakeValue, 2, map[string]uint64{floorUncountedBound: 5})
}

// F6. A matching sequence the holder read, which the stream removes before the floor passes it,
// counts once as unread, and never as floor passed.
func TestADeletedMatchingSequenceCountsUncounted(t *testing.T) {
	t.Parallel()
	rig := newFloorCountRig(t)
	wake := rig.durable(t, floorWake, []string{floorWakeSubject})
	a := rig.holder(t, "a")
	a.read(t)
	stored := rig.storeN(t, floorWakeSubject, 3)
	a.read(t)
	rig.deleted(t, stored[1])
	wake.acked(t, stored[0], stored[2])
	wake.awaitFloor(t, stored[2])
	a.read(t)

	_, state := rig.checkpoint(t)
	requireCounted(t, "after the floor passed the removed message", state, floorWakeValue, 2, map[string]uint64{floorUncountedUnread: 1})
	a.read(t)
	_, state = rig.checkpoint(t)
	requireCounted(t, "after a later read", state, floorWakeValue, 2, map[string]uint64{floorUncountedUnread: 1})
	a.served(t, "after a later read", floorUncountedSeries(floorWakeValue, floorUncountedUnread), 1)
}

// F7. Past the pending bound, the oldest pending sequence of the durable that holds the most is
// classified as bound in the same checkpoint and leaves the list, never in silence, and joins the
// span of counted sequences the bound takes one of; the floor's later pass counts only what stayed
// pending, so each message counts once.
func TestAPendingFloorBoundClassifiesInsteadOfDropping(t *testing.T) {
	t.Parallel()
	rig := newFloorCountRig(t)
	wake := rig.durable(t, floorWake, []string{floorWakeSubject})
	a := rig.holder(t, "a", boundedAt(2))
	a.read(t)
	stored := rig.storeN(t, floorWakeSubject, 4)
	a.read(t)

	_, state := rig.checkpoint(t)
	requireCounted(t, "past the bound", state, floorWakeValue, 0, map[string]uint64{floorUncountedBound: 3})
	requireDurable(t, "past the bound", state, floorWake, 0, 0, stored[3:])
	requireCountedSpans(t, "past the bound", state, floorWake, floorSpans{{First: stored[0], Last: stored[2]}})
	a.served(t, "past the bound", floorPendingMetric, 1)

	wake.acked(t, stored...)
	wake.awaitFloor(t, stored[3])
	a.read(t)
	_, state = rig.checkpoint(t)
	requireCounted(t, "once the floor passed them all", state, floorWakeValue, 1, map[string]uint64{floorUncountedBound: 3})
	a.served(t, "once the floor passed them all", floorPendingMetric, 0)
}

// F8. A durable the list names missing or offline, or leaves out while it still exists, keeps its
// generation and frontier and its position; it leaves only once ConsumerGone proves it deleted,
// and keeps its generation then, observing nothing more.
func TestAnOfflineDurableRetainsItsKnownGenerationAndFloor(t *testing.T) {
	t.Parallel()
	rig := newFloorCountRig(t)
	wake := rig.durable(t, floorWake, []string{floorWakeSubject})
	stored := rig.storeN(t, floorWakeSubject, 2)
	wake.acked(t, stored[0])
	wake.awaitFloor(t, stored[0])
	a := rig.holder(t, "a")
	a.read(t)
	_, known := rig.checkpoint(t)
	requireDurable(t, "at the first read", known, floorWake, stored[0], stored[0], stored[1:])
	created := known.Durables[floorWake].Created

	wake.acked(t, stored[1])
	wake.awaitFloor(t, stored[1])
	without := func(list bus.ConsumerList) bus.ConsumerList {
		list.Consumers = slices.DeleteFunc(slices.Clone(list.Consumers), func(info *jetstream.ConsumerInfo) bool { return info.Name == floorWake })
		return list
	}
	for _, row := range []struct {
		what string
		list func(bus.ConsumerList) bus.ConsumerList
	}{
		{"named missing", func(list bus.ConsumerList) bus.ConsumerList {
			list = without(list)
			list.Missing = append(slices.Clone(list.Missing), floorWake)
			return list
		}},
		{"named offline", func(list bus.ConsumerList) bus.ConsumerList {
			list = without(list)
			list.Missing = append(slices.Clone(list.Missing), floorWake)
			list.Offline = map[string]string{floorWake: "a configuration this server cannot run"}
			return list
		}},
		{"left out while it exists", without},
	} {
		a.readList(t, row.list(a.list(t)))
		_, state := rig.checkpoint(t)
		durable := state.Durables[floorWake]
		if durable == nil || durable.Gone || !durable.Created.Equal(created) || durable.Frontier != stored[0] {
			t.Fatalf("with the durable %s, the checkpoint tracks it as %+v, want its generation %s and frontier %d kept", row.what, durable, created, stored[0])
		}
		a.served(t, "with the durable "+row.what, floorPositionSeries(floorWakeValue), stored[0])
	}

	if err := rig.js.DeleteConsumer(rig.ctx, bus.Stream, floorWake); err != nil {
		t.Fatalf("delete the durable: %v", err)
	}
	a.read(t)
	_, state := rig.checkpoint(t)
	if durable := state.Durables[floorWake]; durable == nil || !durable.Gone || !durable.Created.Equal(created) || durable.Frontier != stored[0] {
		t.Fatalf("with the durable deleted, the checkpoint tracks it as %+v, want it gone with its generation %s and frontier %d kept", durable, created, stored[0])
	}
	if got, ok := a.sample(t, floorPositionSeries(floorWakeValue)); ok {
		t.Fatalf("with the durable deleted, the holder serves its position %v, want none", got)
	}
}

// F8. A durable that a two-page read leaves out, as a deletion of another durable during it shifts
// the later page, keeps its state, as does every other durable, while the deleted one leaves once
// ConsumerGone proves it deleted.
func TestADurableDeletedDuringAPagedListLeavesTheOthersState(t *testing.T) {
	t.Parallel()
	rig := newFloorCountRig(t)
	const shifted = "legion-go-acme-github"
	wake := rig.durable(t, floorWake, []string{floorWakeSubject})
	github := rig.durable(t, shifted, []string{floorOtherSubject})
	unlisted := rig.durable(t, floorUnlisted, nil)
	a := rig.holder(t, "a")
	a.read(t)
	m := rig.store(t, floorWakeSubject)
	o := rig.store(t, floorOtherSubject)
	a.read(t)
	unlisted.acked(t, m, o)
	wake.acked(t, m)
	wake.awaitFloor(t, m)
	unlisted.awaitFloor(t, o)
	a.read(t)
	_, before := rig.checkpoint(t)

	if err := rig.js.DeleteConsumer(rig.ctx, bus.Stream, floorWake); err != nil {
		t.Fatalf("delete %s: %v", floorWake, err)
	}
	list := a.list(t)
	list.Consumers = slices.DeleteFunc(list.Consumers, func(info *jetstream.ConsumerInfo) bool { return info.Name == shifted })
	a.readList(t, list)

	_, after := rig.checkpoint(t)
	if durable := after.Durables[floorWake]; durable == nil || !durable.Gone {
		t.Fatalf("the deleted durable is tracked as %+v, want it gone", durable)
	}
	for _, name := range []string{shifted, floorUnlisted} {
		was, is := *before.Durables[name], *after.Durables[name]
		if is.Gone || !is.Created.Equal(was.Created) || is.Frontier != was.Frontier || is.Floor != was.Floor || !slices.Equal(is.Pending, was.Pending) {
			t.Fatalf("the durable %s is tracked as %+v after the read, want its state %+v kept", name, is, was)
		}
	}
	for _, value := range []string{floorWakeValue, servicedurables.Label(shifted), metrics.Other} {
		if after.FloorPassed[value] != before.FloorPassed[value] || !maps.Equal(after.Uncounted[value], before.Uncounted[value]) {
			t.Fatalf("the totals of %s moved from %d %v to %d %v", value, before.FloorPassed[value], before.Uncounted[value], after.FloorPassed[value], after.Uncounted[value])
		}
	}
	github.acked(t, o)
	github.awaitFloor(t, o)
	a.read(t)
	_, last := rig.checkpoint(t)
	requireCounted(t, "the durable the read left out, once its floor passed its message", last, servicedurables.Label(shifted), 1, nil)
}

// F9. A former holder's write after a successor claimed the checkpoint is refused by the
// checkpoint's revision: it publishes nothing of its proposal, stops counting under its pin id,
// and the successor's counts stand.
func TestAStaleCensusOwnerCannotOverwriteTheNewOwner(t *testing.T) {
	t.Parallel()
	rig := newFloorCountRig(t)
	wake := rig.durable(t, floorWake, []string{floorWakeSubject})
	a := rig.holder(t, "a")
	a.read(t)
	stored := rig.storeN(t, floorWakeSubject, 2)
	a.read(t)

	b := rig.holder(t, "b")
	b.read(t)
	claimed, _ := rig.checkpoint(t)
	if claimed.Record.Owner == "" || claimed.Record.Owner == a.counter.owner || claimed.Record.Owner != b.counter.owner {
		t.Fatalf("the checkpoint's owner is %q, want b's %q, not a's %q", claimed.Record.Owner, b.counter.owner, a.counter.owner)
	}
	wake.acked(t, stored...)
	wake.awaitFloor(t, stored[1])
	published := a.passes()
	a.read(t)

	read, state := rig.checkpoint(t)
	if read.Revision != claimed.Revision || read.Record.Owner != b.counter.owner {
		t.Fatalf("after the former holder's read the checkpoint is at revision %d owned by %q, want b's claim at %d", read.Revision, read.Record.Owner, claimed.Revision)
	}
	requireCounted(t, "after the former holder's refused write", state, floorWakeValue, 0, nil)
	for _, event := range a.passed(published) {
		if event.boundary == barrierFloorAfterPublish {
			t.Fatalf("the former holder published a commit after b claimed the checkpoint: %+v", event)
		}
	}
	a.served(t, "after the former holder's refused write", floorPassedSeries(floorWakeValue), 0)
	if a.counter.stopped != a.pin {
		t.Fatalf("the former holder goes on counting under its pin id %q after another owner claimed the checkpoint", a.pin)
	}

	b.read(t)
	a.read(t)
	read, state = rig.checkpoint(t)
	requireCounted(t, "once b counted", state, floorWakeValue, 2, nil)
	if read.Record.Owner != b.counter.owner {
		t.Fatalf("the checkpoint's owner is %q after the former holder read again, want b's", read.Record.Owner)
	}
	testwait.Until(t, "the former holder to serve b's committed totals from its watcher", func() (float64, bool) {
		got, ok := a.sample(t, floorPassedSeries(floorWakeValue))
		return got, ok && got == 2
	})
}

// F10. A new holder starts from the committed checkpoint: it rebuilds above each durable's
// committed frontier, counts the advance it did not see once, and adds no earlier total again.
func TestTheNewHolderRebuildsFromTheCommittedGenerationAndFrontier(t *testing.T) {
	t.Parallel()
	rig := newFloorCountRig(t)
	wake := rig.durable(t, floorWake, []string{floorWakeSubject})
	a := rig.holder(t, "a")
	a.read(t)
	first := rig.storeN(t, floorWakeSubject, 2)
	a.read(t)
	wake.acked(t, first...)
	wake.awaitFloor(t, first[1])
	a.read(t)
	second := rig.storeN(t, floorWakeSubject, 3)
	a.read(t)
	_, committed := rig.checkpoint(t)
	requireCounted(t, "before the change of holder", committed, floorWakeValue, 2, nil)

	b := rig.holder(t, "b")
	wake.acked(t, second...)
	wake.awaitFloor(t, second[2])
	b.read(t)
	_, state := rig.checkpoint(t)
	requireCounted(t, "after the new holder counted", state, floorWakeValue, 5, nil)
	requireDurable(t, "after the new holder counted", state, floorWake, second[2], second[2], nil)
	b.served(t, "after the new holder counted", floorPassedSeries(floorWakeValue), 5)
}

// A takeover restores the committed pending runs and reads on from the committed read frontier:
// the read frontier stands above the frontier F, with matching messages below it still pending;
// the stream removes a message below the read frontier that the durable does not match; the new
// holder counts each pending message once, as the floor passes it, and the removed message,
// which the runs show was read and did not match, counts as nothing, where a rebuild from F would
// take it for a hole never read.
func TestATakeoverRestoresThePendingRunsAndReadsOnFromTheReadFrontier(t *testing.T) {
	t.Parallel()
	rig := newFloorCountRig(t)
	wake := rig.durable(t, floorWake, []string{floorWakeSubject})
	a := rig.holder(t, "a")
	a.read(t)
	m1 := rig.store(t, floorWakeSubject)
	other := rig.store(t, floorOtherSubject)
	m2 := rig.store(t, floorWakeSubject)
	a.read(t)
	_, kept := rig.checkpoint(t)
	requireDurable(t, "before the takeover", kept, floorWake, 0, 0, []uint64{m1, m2})
	if kept.ReadFrontier != m2 || kept.Durables[floorWake].Observed != m2 {
		t.Fatalf("the checkpoint's read frontier is %d and the durable observed through %d, want both at %d, above the frontier 0", kept.ReadFrontier, kept.Durables[floorWake].Observed, m2)
	}
	rig.deleted(t, other)
	wake.acked(t, m1, m2)
	wake.awaitFloor(t, m2)

	b := rig.holder(t, "b")
	b.read(t)
	_, state := rig.checkpoint(t)
	requireCounted(t, "after the takeover", state, floorWakeValue, 2, nil)
	requireDurable(t, "after the takeover", state, floorWake, m2, m2, nil)
	b.read(t)
	_, state = rig.checkpoint(t)
	requireCounted(t, "after a later read", state, floorWakeValue, 2, nil)
}

// One read of the stream spans at most its bound of sequences: a read stops there, keeps that
// sequence as its read frontier and the durables' frontiers, and the next read of the consumer list
// goes on from it. Across the reads each matching message is classified once: as floor passed,
// and as unread for one the stream removed before any read reached it, while a message the
// durable does not match counts nothing.
func TestAFloorReadStopsAtItsBoundAndGoesOnAtTheNextRead(t *testing.T) {
	t.Parallel()
	rig := newFloorCountRig(t)
	wake := rig.durable(t, floorWake, []string{floorWakeSubject})
	a := rig.holder(t, "a", readingAtMost(4))
	a.read(t)
	matching := rig.storeN(t, floorWakeSubject, 4)
	rig.store(t, floorOtherSubject)
	matching = append(matching, rig.storeN(t, floorWakeSubject, 4)...)
	removed := matching[5]
	acked := slices.DeleteFunc(slices.Clone(matching), func(sequence uint64) bool { return sequence == removed })
	wake.take(t, matching...)
	rig.deleted(t, removed)
	wake.acked(t, acked...)
	wake.awaitFloor(t, matching[7])

	want := []struct {
		frontier, passed, unread uint64
	}{{matching[3], 4, 0}, {matching[6], 6, 1}, {matching[7], 7, 1}, {matching[7], 7, 1}}
	for i, row := range want {
		a.read(t)
		_, state := rig.checkpoint(t)
		what := fmt.Sprintf("after read %d", i+1)
		if state.ReadFrontier != row.frontier || state.Durables[floorWake].Frontier != row.frontier {
			t.Fatalf("%s: the checkpoint's read frontier is %d and the durable's frontier %d, want both at %d", what, state.ReadFrontier, state.Durables[floorWake].Frontier, row.frontier)
		}
		requireCounted(t, what, state, floorWakeValue, row.passed, map[string]uint64{floorUncountedUnread: row.unread})
	}
}

// A read bound that stops inside a recreation interval classifies the interval as far as the read
// frontier reached, keeps the old generation and the replacement's first floor in the checkpoint,
// and leaves the rest of the interval to the next read: a holder that takes over goes on with it.
// The interval ends at the replacement's first floor, never at a later floor of the replacement,
// so what the replacement acknowledged after it counts as floor passed, and each of the old
// generation's messages counts once as recreated.
func TestABoundedReadInsideARecreationIntervalGoesOnAcrossAHandover(t *testing.T) {
	t.Parallel()
	rig := newFloorCountRig(t)
	wake := rig.durable(t, floorWake, []string{floorWakeSubject})
	a := rig.holder(t, "a", readingAtMost(3))
	a.read(t)
	stored := rig.storeN(t, floorWakeSubject, 6)
	a.read(t)
	a.read(t)
	wake.acked(t, stored[:5]...)
	wake.remade(t, stored[4]+1)
	a.read(t)
	_, state := rig.checkpoint(t)
	durable := state.Durables[floorWake]
	requireCounted(t, "at the read inside the interval", state, floorWakeValue, 0, map[string]uint64{floorUncountedRecreated: 3})
	if durable.Replacement == nil || durable.Replacement.FirstFloor != stored[4] || durable.Frontier != stored[2] || durable.Created.Equal(wake.consumer.CachedInfo().Created) {
		t.Fatalf("at the read inside the interval the checkpoint tracks %s as %+v (replacement %+v), want the old generation at frontier %d and the replacement's first floor %d", floorWake, *durable, durable.Replacement, stored[2], stored[4])
	}

	wake.acked(t, stored[5])
	wake.awaitFloor(t, stored[5])
	b := rig.holder(t, "b", readingAtMost(3))
	b.read(t)
	_, state = rig.checkpoint(t)
	durable = state.Durables[floorWake]
	requireCounted(t, "once the successor finished the interval", state, floorWakeValue, 0, map[string]uint64{floorUncountedRecreated: 5})
	if durable.Replacement != nil || durable.Frontier != stored[4] || !durable.Created.Equal(wake.consumer.CachedInfo().Created) {
		t.Fatalf("once the successor finished the interval the checkpoint tracks %s as %+v, want the replacement's generation at its first floor %d", floorWake, *durable, stored[4])
	}
	b.read(t)
	_, state = rig.checkpoint(t)
	requireCounted(t, "once the replacement's floor passed its own message", state, floorWakeValue, 1, map[string]uint64{floorUncountedRecreated: 5})
}

// F16. A matching message the durable's delivery limit ends, then a later matching message
// acknowledged: the floor passes the ended message at that later acknowledgement (nats-server
// v2.15.1), and the floor-passed total counts it once, as it counts an acknowledged one.
func TestAMessageTheDeliveryLimitEndsCountsAsFloorPassed(t *testing.T) {
	t.Parallel()
	rig := newFloorCountRig(t)
	wake := rig.durable(t, floorWake, []string{floorWakeSubject}, func(config *jetstream.ConsumerConfig) { config.MaxDeliver = 2 })
	a := rig.holder(t, "a")
	a.read(t)
	ended := rig.store(t, floorWakeSubject)
	a.read(t)
	for range 2 {
		wake.take(t, ended)
		if err := wake.delivered[ended].Nak(); err != nil {
			t.Fatalf("nak %d: %v", ended, err)
		}
		delete(wake.delivered, ended)
	}
	later := rig.store(t, floorWakeSubject)
	wake.acked(t, later)
	wake.awaitFloor(t, later)
	a.read(t)

	_, state := rig.checkpoint(t)
	requireCounted(t, "once a later acknowledgement moved the floor past the ended message", state, floorWakeValue, 2, nil)
}

// A checkpoint larger than one message is written as chunks under one manifest head, and only the
// head's commit makes it the listener's: until the holder publishes the commit, it serves the
// totals it served, and a listener that does not count serves the new totals once its watcher
// holds the committed head. Each commit that replaces a chunked checkpoint deletes that one's
// chunks (kvchunk.Write deletes the replaced layout's chunks once its head lands, which the
// holder's next commit is fenced on), so the bucket holds the chunks of the newest manifest alone.
func TestAChunkedFloorCheckpointPublishesOnlyItsCommittedHead(t *testing.T) {
	t.Parallel()
	const maxPayload = 8192
	_, url := testnats.StartConfig(t, "max_payload: "+strconv.Itoa(maxPayload)+"\n", []string{"-js"}, true)
	rig := floorRigAt(t, url)
	var filters []string
	for d := range 8 {
		name := fmt.Sprintf("legion-go-chunk%d-wake", d)
		filters = nil
		for i := range 30 {
			filters = append(filters, fmt.Sprintf("notifications.team.floor-chunk-%d-%02d", d, i))
		}
		rig.durable(t, name, filters)
	}
	chunked := rig.durable(t, floorWake, []string{floorWakeSubject})
	a := rig.holder(t, "a")
	other := openCensusStore(t, rig.ctx, url)
	otherMet := metrics.New()
	registerFloorSeries(otherMet, other)
	a.read(t)
	read, _ := rig.checkpoint(t)
	if size := len(read.Record.State); size <= maxPayload {
		t.Fatalf("UNKNOWN: the checkpoint's state is %d bytes, within the server's max payload of %d", size, maxPayload)
	}
	first := requireChunked(t, rig, url)

	stored := rig.storeN(t, floorWakeSubject, 3)
	a.read(t)
	chunked.acked(t, stored...)
	chunked.awaitFloor(t, stored[2])
	committed := a.hold(barrierFloorAfterCommitBeforePublish)
	done := a.readAsync(t)
	committed.await(t)
	_, state := rig.checkpoint(t)
	requireCounted(t, "at the commit, before its publication", state, floorWakeValue, 3, nil)
	a.served(t, "at the commit, before its publication", floorPassedSeries(floorWakeValue), 0)
	testwait.Until(t, "the listener that does not count to serve the committed head", func() (float64, bool) {
		got, ok := listenertest.SampleOf(t, string(otherMet.Text(floorPassedMetric)), floorPassedSeries(floorWakeValue))
		return got, ok && got == 3
	})
	committed.open()
	testwait.Receive(t, "the holder's read to end", done)
	a.served(t, "once the commit is published", floorPassedSeries(floorWakeValue), 3)
	if last := requireChunked(t, rig, url); len(first) != 1 || len(last) != 1 || last[0] == first[0] {
		t.Fatalf("after three chunked commits the bucket holds chunks of the generations %v, and after the first %v: want the newest manifest's alone", last, first)
	}
}

// requireChunked fails unless the census bucket at url holds the floor checkpoint as chunks, one
// chunk key at least beside the head, and answers each generation its chunk keys name
// (=chunk.<generation>.<index>).
func requireChunked(t *testing.T, rig *floorCountRig, url string) []string {
	t.Helper()
	kv, err := rig.js.KeyValue(rig.ctx, bus.CensusBucket)
	if err != nil {
		t.Fatalf("open the census bucket at %s: %v", url, err)
	}
	keys, err := kv.ListKeys(rig.ctx)
	if err != nil {
		t.Fatalf("list the census bucket's keys: %v", err)
	}
	generations := map[string]bool{}
	for key := range keys.Keys() {
		if kvchunk.IsChunkKey(key) {
			generation, _, _ := strings.Cut(strings.TrimPrefix(key, kvchunk.Prefix), ".")
			generations[generation] = true
		}
	}
	if len(generations) == 0 {
		t.Fatal("the census bucket holds the floor checkpoint with no chunk")
	}
	return slices.Sorted(maps.Keys(generations))
}

// A commit of the checkpoint whose answer is lost is read back by its nonce: the write that landed
// is the holder's commit, published once, and nothing is written or counted again.
func TestAnUncertainFloorCommitIsResolvedByItsNonce(t *testing.T) {
	t.Parallel()
	rig := newFloorCountRig(t)
	relay := testnats.StartReplyHoldRelay(t, rig.url, testnats.KVSubject(bus.CensusBucket, censusstate.FloorKey))
	passing := passAnswers(t, relay)
	wake := rig.durable(t, floorWake, []string{floorWakeSubject})
	a := rig.holder(t, "a", floorStoreThrough(relay.URL()), floorRequestsWithin(time.Second))
	a.read(t)
	stored := rig.storeN(t, floorWakeSubject, 2)
	a.read(t)
	wake.acked(t, stored...)
	wake.awaitFloor(t, stored[1])
	before, _ := rig.checkpoint(t)

	gate := a.hold(barrierFloorBeforeCommit)
	done := a.readAsync(t)
	gate.await(t)
	passing.stop()
	published := a.passes()
	gate.open()
	testwait.Eventually(t, "the relay to hold the answer of the commit", relay.Held)
	testwait.Receive(t, "the holder's read to end", done)
	relay.Drop()

	read, state := rig.checkpoint(t)
	if read.Revision != before.Revision+1 {
		t.Fatalf("the checkpoint is at revision %d, want the one commit past %d that landed", read.Revision, before.Revision)
	}
	requireCounted(t, "after the commit was read back", state, floorWakeValue, 2, nil)
	var publications int
	for _, event := range a.passed(published) {
		if event.boundary == barrierFloorAfterPublish {
			publications++
			if event.floor.Nonce != read.Record.Nonce {
				t.Fatalf("the holder published the commit %+v, want the one that landed, %s", event.floor, read.Record.Nonce)
			}
		}
	}
	if publications != 1 {
		t.Fatalf("the holder published %d commits, want the one whose answer was lost", publications)
	}
	a.served(t, "after the commit was read back", floorPassedSeries(floorWakeValue), 2)
	a.read(t)
	again, state := rig.checkpoint(t)
	if again.Revision != read.Revision {
		t.Fatalf("a later read wrote the checkpoint again at revision %d, want it at %d", again.Revision, read.Revision)
	}
	requireCounted(t, "after a later read", state, floorWakeValue, 2, nil)
}

// The position series is each value's lowest acknowledgement floor, AckFloor.Stream, among its
// durables, served by the census holder alone; no session consumer, not the census durable and not
// a read consumer of the floor counting's own (bus.SessionConsumers.StoredSubjects, which names no
// durable) shows, and a listener that does not hold the count serves none. The read consumer is no
// service durable for the census either: no recipient, no floor and no position.
func TestTheFloorPositionIsTheLowestFloorOfItsValue(t *testing.T) {
	t.Parallel()
	rig := newFloorCountRig(t)
	acme := rig.durable(t, floorWake, []string{floorWakeSubject})
	beta := rig.durable(t, "legion-go-beta-wake", []string{floorWakeSubject})
	listenerA := rig.durable(t, bus.ListenerDurable("floor-a"), []string{floorWakeSubject})
	listenerB := rig.durable(t, bus.ListenerDurable("floor-b"), []string{floorWakeSubject})
	session, _ := bus.SessionConsumerName("ses_floor_position")
	rig.durable(t, session, []string{floorWakeSubject})
	stored := rig.storeN(t, floorWakeSubject, 3)
	acme.acked(t, stored[0])
	beta.acked(t, stored...)
	listenerA.acked(t, stored[0], stored[1])
	listenerB.acked(t, stored[0])
	acme.awaitFloor(t, stored[0])
	beta.awaitFloor(t, stored[2])
	listenerA.awaitFloor(t, stored[1])
	listenerB.awaitFloor(t, stored[0])
	reader, err := rig.js.CreateConsumer(rig.ctx, bus.Stream, jetstream.ConsumerConfig{Name: "envoy-stored-subjects-held", DeliverPolicy: jetstream.DeliverByStartSequencePolicy,
		OptStartSeq: 1, AckPolicy: jetstream.AckNonePolicy, HeadersOnly: true, MemoryStorage: true, Replicas: 1, InactiveThreshold: time.Hour})
	if err != nil {
		t.Fatalf("make a read consumer as the floor counting's: %v", err)
	}
	readerName := reader.CachedInfo().Name

	a := rig.holder(t, "a")
	a.read(t)
	a.served(t, "the daemon's wake durables", floorPositionSeries(floorWakeValue), stored[0])
	a.served(t, "the listeners' machine durables", floorPositionSeries(servicedurables.Label(bus.ListenerDurable("x"))), stored[0])
	body := string(a.met.Text(floorPositionMetric))
	for line := range strings.Lines(body) {
		if strings.HasPrefix(line, floorPositionMetric+"{") && !strings.Contains(line, `durable="`+floorWakeValue+`"`) && !strings.Contains(line, `durable="listener"`) {
			t.Fatalf("the holder serves a position of a durable that is no service durable of the row: %q", line)
		}
	}
	list := a.list(t)
	if !slices.ContainsFunc(list.Consumers, func(info *jetstream.ConsumerInfo) bool { return info.Name == readerName }) {
		t.Fatalf("UNKNOWN: the list read the holder made does not meet the read consumer %s", readerName)
	}
	if _, state := rig.checkpoint(t); state.Durables[readerName] != nil {
		t.Fatalf("the checkpoint tracks the read consumer %s as %+v, want it untracked", readerName, *state.Durables[readerName])
	}
	var durables censusDurables
	durables.read(list, func(string) bool { return false })
	if filters, ok := durables.listed.Load().filters[readerName]; ok {
		t.Fatalf("the census counts the read consumer %s as a service durable filtered on %v", readerName, filters)
	}

	listenerB.acked(t, stored[1], stored[2])
	listenerB.awaitFloor(t, stored[2])
	a.read(t)
	a.served(t, "once listener-floor-b is past listener-floor-a", floorPositionSeries("listener"), stored[1])

	a.counter.tick(rig.ctx, a.pin, a.list(t))
	if got, ok := a.sample(t, floorPositionSeries(floorWakeValue)); ok {
		t.Fatalf("a listener the census entry does not pin serves the position %v, want none", got)
	}
}

// In the fresh naming mode the listener's own durable is the consumer its selection record
// selects, which the census reads with a plain read of the record's key at each list read
// (bus.SessionConsumers.ReadSelections): its position is that consumer's floor, under the value of
// its logical name, and no other consumer of it serves one, neither a candidate made before the
// record publishes it nor a predecessor still held after the record moved on. A read whose record
// proves nothing, here a delete marker over its key, switches nothing: the durable keeps the
// contribution it last served, as a consumer missing from an incomplete list does, beside another
// machine's durable of the same value, rather than the floor the list reads now or none at all. A
// holder's first read takes no baseline of the durable while its record proves nothing, and takes
// the selected consumer's once it does. No floor-passed or uncounted total is made for the
// listener's durable, whose acknowledgements its listener counts when it sends them.
func TestOnlyTheSelectedFreshListenerDurableServesItsPosition(t *testing.T) {
	t.Parallel()
	rig := newFloorCountRig(t)
	selectionConn := testnats.Connect(t, rig.url)
	if _, err := consumernames.CreateSessionBucket(rig.ctx, selectionConn, bus.ConnRequester{Conn: selectionConn}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
		t.Fatalf("create the selection bucket: %v", err)
	}
	selection, err := rig.js.KeyValue(rig.ctx, consumernames.SessionBucket)
	if err != nil {
		t.Fatalf("open the selection bucket: %v", err)
	}
	logical := bus.ListenerDurable("fresh-m")
	key := consumernames.DurableKey(logical)
	selects := func(t *testing.T, record consumernames.Record) {
		t.Helper()
		record.Key = key
		data, err := consumernames.EncodeRecord(record)
		if err != nil {
			t.Fatalf("encode the record %+v: %v", record, err)
		}
		if _, err := selection.Put(rig.ctx, key, data); err != nil {
			t.Fatalf("write the record %+v: %v", record, err)
		}
	}
	unreadable := func(t *testing.T) {
		t.Helper()
		if err := selection.Delete(rig.ctx, key); err != nil {
			t.Fatalf("delete the record of %s: %v", logical, err)
		}
	}
	fresh := func(config *jetstream.ConsumerConfig) {
		config.Name, config.Metadata = config.Durable, consumernames.DurableNaming().Metadata(key)
	}
	rig.durable(t, floorWake, []string{floorWakeSubject})
	stored := rig.storeN(t, floorWakeSubject, 12)
	fixed := rig.durable(t, bus.ListenerDurable("fixed-m"), []string{floorWakeSubject})
	fixed.acked(t, stored[:11]...)
	fixed.awaitFloor(t, stored[10])
	predecessor := rig.durable(t, consumernames.FreshName(logical), []string{floorWakeSubject}, fresh)
	predecessor.acked(t, stored[:5]...)
	predecessor.awaitFloor(t, stored[4])
	candidate := rig.durable(t, consumernames.FreshName(logical), []string{floorWakeSubject}, fresh)
	if !candidate.consumer.CachedInfo().Created.After(predecessor.consumer.CachedInfo().Created) {
		t.Fatalf("UNKNOWN: the candidate %s was not created after %s", candidate.name, predecessor.name)
	}
	listener := floorPositionSeries(servicedurables.Label(logical))

	selects(t, consumernames.Record{Current: predecessor.name, Start: 1,
		Op: &consumernames.Op{Kind: consumernames.OpReplace, Candidate: candidate.name, Old: predecessor.name, ReservedAt: time.Now()}})
	a := rig.holder(t, "a")
	a.readSelected(t)
	a.served(t, "a first read of two consumers of the durable, the record selecting the older and naming the newer its candidate", listener, stored[4])

	predecessor.acked(t, stored[5:9]...)
	predecessor.awaitFloor(t, stored[8])
	unreadable(t)
	a.readSelected(t)
	a.served(t, "a read whose record proves nothing, the selected consumer's floor moved on", listener, stored[4])

	candidate.acked(t, stored[:10]...)
	candidate.awaitFloor(t, stored[9])
	selects(t, consumernames.Record{Current: candidate.name, Start: 1, Retired: []string{predecessor.name}})
	a.readSelected(t)
	a.served(t, "the record selecting the candidate, its predecessor still held below it", listener, stored[9])

	b := rig.holder(t, "b")
	unreadable(t)
	b.readSelected(t)
	b.served(t, "a holder's first read while the record proves nothing", listener, stored[10])
	selects(t, consumernames.Record{Current: candidate.name, Start: 1, Retired: []string{predecessor.name}})
	b.readSelected(t)
	b.served(t, "that holder's read once the record answers", listener, stored[9])

	for _, metric := range []string{floorPassedMetric, floorUncountedMetric} {
		for line := range strings.Lines(string(a.met.Text(metric))) {
			if strings.Contains(line, `durable="listener"`) {
				t.Fatalf("the holder serves a total of the listener's durable: %q", line)
			}
		}
	}
	if _, state := rig.checkpoint(t); slices.ContainsFunc(slices.Collect(maps.Keys(state.Durables)), func(name string) bool { return strings.HasPrefix(name, consumernames.ListenerDurablePrefix) }) {
		t.Fatalf("the checkpoint tracks a listener's durable among %v", slices.Sorted(maps.Keys(state.Durables)))
	}
}

// Every listener that runs the census serves the totals of the newest committed checkpoint its
// store's watcher holds, though it does not count: none before a checkpoint exists, then the
// holder's committed totals.
func TestANonHolderServesTheNewestCommittedTotals(t *testing.T) {
	t.Parallel()
	rig := newFloorCountRig(t)
	wake := rig.durable(t, floorWake, []string{floorWakeSubject})
	other := openCensusStore(t, rig.ctx, rig.url)
	otherMet := metrics.New()
	registerFloorSeries(otherMet, other)
	served := func() (float64, bool) {
		return listenertest.SampleOf(t, string(otherMet.Text(floorPassedMetric)), floorPassedSeries(floorWakeValue))
	}
	if got, ok := served(); ok {
		t.Fatalf("the listener serves %v before any checkpoint exists, want no sample", got)
	}

	a := rig.holder(t, "a")
	a.read(t)
	stored := rig.storeN(t, floorWakeSubject, 3)
	a.read(t)
	wake.acked(t, stored...)
	wake.awaitFloor(t, stored[2])
	a.read(t)
	testwait.Until(t, "the listener that does not count to serve the holder's committed total", func() (float64, bool) {
		got, ok := served()
		return got, ok && got == 3
	})
	if got, ok := listenertest.SampleOf(t, string(otherMet.Text(floorUncountedMetric)), floorUncountedSeries(floorWakeValue, floorUncountedUnread)); !ok || got != 0 {
		t.Fatalf("the listener serves the unread total %v (served: %t), want the committed 0", got, ok)
	}
}

// Losing the checkpoint loses the totals it held, so a reader needs a committed epoch identity
// beside the replacement totals, including on a listener that does not hold the count.
func TestAFloorCheckpointTheBucketDoesNotHoldStartsALoggedNewEpoch(t *testing.T) {
	t.Parallel()
	rig := newFloorCountRig(t)
	wake := rig.durable(t, floorWake, []string{floorWakeSubject})
	a := rig.holder(t, "a")
	a.read(t)
	first, _ := rig.checkpoint(t)
	firstEpoch := requireFloorEpoch(t, a, first)
	requireNewEpochLogged(t, a, first)
	stored := rig.store(t, floorWakeSubject)
	a.read(t)
	wake.acked(t, stored)
	wake.awaitFloor(t, stored)
	a.read(t)
	_, state := rig.checkpoint(t)
	requireCounted(t, "before the checkpoint was deleted", state, floorWakeValue, 1, nil)
	requireNewEpochLogged(t, a, first)
	if epoch := requireFloorEpoch(t, a, first); !epoch.Equal(firstEpoch) {
		t.Fatalf("an ordinary commit moved the epoch from %s to %s", firstEpoch, epoch)
	}

	kv, err := rig.js.KeyValue(rig.ctx, bus.CensusBucket)
	if err != nil {
		t.Fatalf("open the census bucket: %v", err)
	}
	if err := kv.Delete(rig.ctx, censusstate.FloorKey); err != nil {
		t.Fatalf("delete the floor checkpoint: %v", err)
	}
	b := rig.holder(t, "b")
	gate := b.hold(barrierFloorAfterCommitBeforePublish)
	t.Cleanup(gate.open)
	done := b.readAsync(t)
	gate.await(t)
	if body := string(b.met.Text(floorPassedMetric, "envoy_service_durable_floor_epoch_start_seconds")); strings.Contains(body, "\nenvoy_service_durable_floor_epoch_start_seconds ") || strings.Contains(body, "\n"+floorPassedMetric+"{") {
		t.Fatalf("the holder published its new epoch or totals before publication:\n%s", body)
	}
	gate.open()
	testwait.Receive(t, "the new epoch's commit to publish", done)
	renewed, state := rig.checkpoint(t)
	requireCounted(t, "in the epoch over the deleted checkpoint", state, floorWakeValue, 0, nil)
	requireNewEpochLogged(t, b, renewed)
	renewedEpoch := requireFloorEpoch(t, b, renewed)
	if !renewedEpoch.After(firstEpoch) {
		t.Fatalf("the replacement epoch started at %s, want after %s", renewedEpoch, firstEpoch)
	}
	testwait.Until(t, "the non-holder to serve the new epoch and its zero totals together", func() (string, bool) {
		body := string(a.met.Text(floorPassedMetric, "envoy_service_durable_floor_epoch_start_seconds"))
		epoch, hasEpoch := listenertest.SampleOf(t, body, "envoy_service_durable_floor_epoch_start_seconds")
		passed, hasPassed := listenertest.SampleOf(t, body, floorPassedSeries(floorWakeValue))
		return body, hasEpoch && hasPassed && epoch == float64(renewedEpoch.UnixNano())/1e9 && passed == 0
	})
}

// requireNewEpochLogged fails unless h logged one new epoch of the floor checkpoint, the one read
// holds, naming its stream and revision.
func requireNewEpochLogged(t *testing.T, h *floorHolder, read censusstate.FloorRead) {
	t.Helper()
	lines := h.logs.Lines("floor checkpoint new epoch")
	if strings.Count(lines, "\n") != 1 || !strings.Contains(lines, fmt.Sprintf(`"revision":%d`, read.Revision)) || !strings.Contains(lines, fmt.Sprintf(`"stream":%q`, read.Record.Stream)) {
		t.Fatalf("%s logged the new epochs %q, want one at revision %d of the stream %s", h.name, lines, read.Revision, read.Record.Stream)
	}
}

// requireFloorEpoch fails unless read's state names its epoch's start and h serves that start,
// and answers it.
func requireFloorEpoch(t *testing.T, h *floorHolder, read censusstate.FloorRead) time.Time {
	t.Helper()
	var state struct {
		EpochStartedAt time.Time `json:"epoch_started_at"`
	}
	if err := json.Unmarshal(read.Record.State, &state); err != nil {
		t.Fatalf("read the checkpoint's epoch start: %v", err)
	}
	if state.EpochStartedAt.IsZero() {
		t.Fatal("the committed floor checkpoint has no epoch start")
	}
	got, ok := h.sample(t, "envoy_service_durable_floor_epoch_start_seconds")
	if !ok || got != float64(state.EpochStartedAt.UnixNano())/1e9 {
		t.Fatalf("epoch series = %v, served %t; want the checkpoint's %s", got, ok, state.EpochStartedAt)
	}
	return state.EpochStartedAt
}

func TestAFloorStateRequiresItsCommittedEpochStart(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, raw string
		valid     bool
	}{
		{"timed", `{"version":1,"epoch_started_at":"2026-12-20T13:00:00Z","floor_passed":{"other":7}}`, true},
		{"missing start", `{"version":1,"floor_passed":{"other":7}}`, false},
		{"bad time", `{"version":1,"epoch_started_at":"not-a-time"}`, false},
		{"future", `{"version":2,"epoch_started_at":"2026-12-20T13:00:00Z"}`, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			state, err := decodeFloorState(json.RawMessage(row.raw))
			totals, totalsErr := decodeFloorTotals(json.RawMessage(row.raw))
			if !row.valid {
				if err == nil || totalsErr == nil {
					t.Fatalf("invalid state %s read as state %+v (%v), totals %+v (%v)", row.raw, state, err, totals, totalsErr)
				}
				return
			}
			if err != nil || totalsErr != nil {
				t.Fatalf("read timed state: %v, totals: %v", err, totalsErr)
			}
			wantStart := time.Date(2026, time.December, 20, 13, 0, 0, 0, time.UTC)
			if !state.clone().EpochStartedAt.Equal(wantStart) || !totals.epochStart.Equal(wantStart) || totals.passed["other"] != 7 {
				t.Fatalf("timed state = %+v, totals = %+v; want epoch %s and passed total 7", state, totals, wantStart)
			}
		})
	}
}
