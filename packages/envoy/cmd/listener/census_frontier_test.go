package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/censusstate"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The state table of the census frontier (docs/architecture.md, "Each batch", "The start rule", "A
// new baseline and a lost record"): each row runs the listener's frontier engine (censusFrontier)
// over a real NATS server, with the census durable and the census record of the census store. A
// row's engines are the listeners of the row; a row holds one at the boundaries the observation
// build names (censusHolder.hold), and ends one there as a kill does (censusGate.kill).

const (
	// frontierSubject is the stream subject the rows store their messages on.
	frontierSubject = "notifications.team.census-frontier"
	// frontierTTL is the PinnedTTL and AckWait of the rows' census durable, the shortest the
	// durable takes: a pin that lapses moves, and an unacknowledged batch comes back, within it.
	frontierTTL = bus.CensusMinPinnedTTL
)

// censusWire is a test's own view of one server's notification stream, census durable and census
// record, on connections of its own: it stores and removes the stream's messages, reads the
// durable's info and reads and writes the record.
type censusWire struct {
	ctx    context.Context
	js     jetstream.JetStream
	stream jetstream.Stream
	// consumers reads the census durable's info, and is an earlier holder's pull (delivered).
	consumers *bus.SessionConsumers
	// admin is the test's own census store, which reads the record from the bucket's leader and
	// writes it where a row moves its revision.
	admin *censusstate.Store
}

// newCensusWire is the test's view of the server at url, whose notification stream exists. It
// reads the durable through consumers, or through a session-consumer connection of its own where
// consumers is nil.
func newCensusWire(t *testing.T, url string, consumers *bus.SessionConsumers) *censusWire {
	t.Helper()
	ctx := testwait.Context(t)
	js, err := jetstream.New(testnats.Connect(t, url), testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	stream, err := js.Stream(ctx, bus.Stream)
	if err != nil {
		t.Fatalf("read the notification stream: %v", err)
	}
	if consumers == nil {
		consumers, err = bus.ConnectSessionConsumers([]string{url}, 0, nil, heldClient(t)...)
		if err != nil {
			t.Fatalf("connect the test's view of the census durable: %v", err)
		}
		t.Cleanup(consumers.Close)
	}
	return &censusWire{ctx: ctx, js: js, stream: stream, consumers: consumers, admin: openCensusStore(t, ctx, url)}
}

// openCensusStore opens a census store on a connection of its own to url, whose bucket calls wait
// to the shared give-up and whose lines go nowhere.
func openCensusStore(t *testing.T, ctx context.Context, url string) *censusstate.Store {
	t.Helper()
	store, err := censusstate.New(testnats.Connect(t, url), censusstate.WithLogger(slog.New(slog.DiscardHandler)),
		censusstate.WithReplicas(1), censusstate.WithOpenWait(untilGiveUp(t)), censusstate.WithServeWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("build a census store: %v", err)
	}
	t.Cleanup(store.StopWatch)
	store.Open(ctx)
	return store
}

// storedOn stores one message on subject and answers its stream sequence.
func (w *censusWire) storedOn(t *testing.T, subject string) uint64 {
	t.Helper()
	ack, err := w.js.Publish(w.ctx, subject, marshalListenerEnvelope(t, listenerTestEnvelope(subject, "census-frontier-"+id.New())))
	if err != nil {
		t.Fatalf("store a message on %s: %v", subject, err)
	}
	return ack.Sequence
}

// stored stores one message on frontierSubject and answers its stream sequence.
func (w *censusWire) stored(t *testing.T) uint64 {
	t.Helper()
	return w.storedOn(t, frontierSubject)
}

// storedN stores n messages and answers their stream sequences, ascending.
func (w *censusWire) storedN(t *testing.T, n int) []uint64 {
	t.Helper()
	sequences := make([]uint64, n)
	for i := range sequences {
		sequences[i] = w.stored(t)
	}
	return sequences
}

// deleted removes each of sequences from inside the stream (DeleteMsg).
func (w *censusWire) deleted(t *testing.T, sequences ...uint64) {
	t.Helper()
	for _, sequence := range sequences {
		if err := w.stream.DeleteMsg(w.ctx, sequence); err != nil {
			t.Fatalf("delete the stored message %d: %v", sequence, err)
		}
	}
}

// purged purges the stream: whole, or as options narrow it.
func (w *censusWire) purged(t *testing.T, options ...jetstream.StreamPurgeOpt) {
	t.Helper()
	if err := w.stream.Purge(w.ctx, options...); err != nil {
		t.Fatalf("purge the stream: %v", err)
	}
}

// frontierRecord reads the census record from the bucket's leader, and fails where the bucket
// holds none.
func (w *censusWire) frontierRecord(t *testing.T) censusstate.FrontierRead {
	t.Helper()
	read, err := w.admin.ReadFrontier(w.ctx)
	if err != nil || read.Record == nil {
		t.Fatalf("read the census record: %+v, %v; want a record", read, err)
	}
	return read
}

// requireCensusRecord fails unless read's record holds the frontier, the awaited sequences and the
// uncounted total given.
func requireCensusRecord(t *testing.T, what string, read censusstate.FrontierRead, frontier uint64, awaited []uint64, uncounted uint64) {
	t.Helper()
	if record := read.Record; record.Frontier != frontier || !slices.Equal(record.Awaited, awaited) || record.Uncounted != uncounted {
		t.Fatalf("%s: the census record holds frontier %d, awaited %v and uncounted %d at revision %d; want frontier %d, awaited %v and uncounted %d",
			what, record.Frontier, record.Awaited, record.Uncounted, read.Revision, frontier, awaited, uncounted)
	}
}

// info reads the census durable's info.
func (w *censusWire) info(t *testing.T) bus.CensusInfo {
	t.Helper()
	info, err := w.consumers.CensusInfo(w.ctx)
	if err != nil {
		t.Fatalf("read the census durable's info: %v", err)
	}
	return info
}

// awaitAcknowledged waits until the census durable's acknowledgement floor is floor with nothing
// delivered left unacknowledged.
func (w *censusWire) awaitAcknowledged(t *testing.T, floor uint64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the census durable's acknowledgement floor to reach %d with nothing unacknowledged", floor), func() (string, bool) {
		info, err := w.consumers.CensusInfo(w.ctx)
		return fmt.Sprintf("%+v (%v)", info, err), err == nil && info.AckFloor == floor && info.NumAckPending == 0
	})
}

// caughtUp waits until the census has acknowledged every message the stream holds, and answers
// the stream's last sequence then (listenertest.CensusCaughtUp). A listener process stores
// messages of its own, its ready report among them, so a row that needs the census idle before its
// own messages waits here.
func (w *censusWire) caughtUp(t *testing.T) uint64 {
	t.Helper()
	return listenertest.CensusCaughtUp(t, w.stream)
}

// unpinned clears the census durable's pin, as a move of the durable's leader does: the server
// pins the client of the next delivery.
func (w *censusWire) unpinned(t *testing.T) {
	t.Helper()
	if err := w.stream.UnpinConsumer(w.ctx, bus.CensusDurable, bus.CensusPriorityGroup); err != nil {
		t.Fatalf("unpin the census durable: %v", err)
	}
}

// delivered is an earlier holder that the server delivered n messages and that ended before it
// committed or acknowledged any: a pull of the test's own takes them, and is never pulled again.
func (w *censusWire) delivered(t *testing.T, n int) []uint64 {
	t.Helper()
	pull, err := w.consumers.OpenCensus(w.ctx)
	if err != nil {
		t.Fatalf("open the earlier holder's pull of the census: %v", err)
	}
	var sequences []uint64
	testwait.Until(t, fmt.Sprintf("the earlier holder to be delivered %d messages", n), func() ([]uint64, bool) {
		batch, err := pull.Fetch(w.ctx)
		if err != nil {
			t.Fatalf("the earlier holder's fetch: %v", err)
		}
		for _, message := range batch {
			if !slices.Contains(sequences, message.Sequence) {
				sequences = append(sequences, message.Sequence)
			}
		}
		return sequences, len(sequences) >= n
	})
	return sequences
}

// frontierRig is a listener's stores on the test's account (knownSessionRig), which every engine
// of the row judges its batches on, with the test's own view of the stream, the census durable
// and the census record (censusWire).
type frontierRig struct {
	*knownSessionRig
	*censusWire
}

// newFrontierRig is the rig on the test's account of the shared server.
func newFrontierRig(t *testing.T) *frontierRig {
	t.Helper()
	return frontierRigOver(t, newKnownSessionRig(t))
}

// frontierRigOver is the rig over known, a listener's stores on a server the row chose.
func frontierRigOver(t *testing.T, known *knownSessionRig) *frontierRig {
	t.Helper()
	waitForRegistry(t, known.harness.registry)
	return &frontierRig{knownSessionRig: known, censusWire: newCensusWire(t, known.url, known.consumers)}
}

// censusEvent is one boundary an engine of a row reported, with its report.
type censusEvent struct {
	boundary string
	census   observedCensus
}

// censusGate is a hold a row armed on one boundary of an engine: the engine's next reach of it
// waits until the row opens the gate, or ends there, as a killed listener does, when the row
// kills it.
type censusGate struct {
	boundary string
	reached  chan observedCensus
	released chan struct{}
	once     sync.Once
	killed   atomic.Bool
}

// await waits until the engine waits at the gate, and answers what it reported there.
func (g *censusGate) await(t *testing.T) observedCensus {
	t.Helper()
	return testwait.Receive(t, "the census engine to reach "+g.boundary, g.reached)
}

// open lets the engine go on.
func (g *censusGate) open() {
	g.once.Do(func() { close(g.released) })
}

// kill ends the engine's goroutine at the gate: nothing after the boundary runs, as in a listener
// killed there.
func (g *censusGate) kill() {
	g.killed.Store(true)
	g.open()
}

// censusHolder is one listener of a row: a frontier engine with its own connections, census store
// and series, the log it writes and every boundary it reported.
type censusHolder struct {
	name   string
	engine *censusFrontier
	series *streamCensusSeries
	met    *metrics.Registry
	store  *censusstate.Store
	logs   *cmdtest.LockedBuffer
	events testwait.Stream[censusEvent]
	// listInterval is the engine's list interval, and fetches how many times it has passed
	// census-before-fetch.
	listInterval time.Duration
	fetches      atomic.Int64
	// nextInfo, when set, answers the engine's next read of the durable's info made at a read of
	// the consumer list (atListRead), the tail rule's, in place of the read, which it is handed
	// (infoOnce). listing says the engine runs atListRead now; only its goroutine touches it.
	nextInfo atomic.Pointer[func(ctx context.Context, read func(context.Context) (bus.CensusInfo, error)) (bus.CensusInfo, error)]
	listing  bool

	mu    sync.Mutex
	gates map[string]*censusGate

	cancel context.CancelFunc
	done   chan struct{}
}

// holderConfig is how a row's engine is built: the URL each of its connections dials, which a row
// points at a relay, the session-consumer connection it pulls on where a row gives one, the
// PinnedTTL it makes the census durable with, the engine's waits, and its judgment.
type holderConfig struct {
	storeURL, getsURL, consumersURL string
	consumers                       *bus.SessionConsumers
	pinnedTTL                       time.Duration
	requestWait, retryWait          time.Duration
	listInterval                    time.Duration
	// listClock is the engine's list schedule's clock, the real one where nil.
	listClock clock.Clock
	judge     func(context.Context, *censusDurables, []bus.CensusMessage) ([]censusCount, error)
}

type holderOption func(*holderConfig)

// newHolder builds the listener name of the row and starts nothing: its engine pulls the census
// durable on a session-consumer connection of its own, reads the stream's stored messages on a
// client of its own, commits through a census store of its own, and judges each batch on the
// rig's copies. Its requests wait to the shared give-up, and it reads the consumer list once an
// hour past its first reads on the real clock, unless options say otherwise.
func (rig *frontierRig) newHolder(t *testing.T, name string, options ...holderOption) *censusHolder {
	t.Helper()
	cfg := holderConfig{
		storeURL: rig.url, getsURL: rig.url, consumersURL: rig.url, pinnedTTL: frontierTTL,
		requestWait: untilGiveUp(t), retryWait: 50 * time.Millisecond, listInterval: time.Hour,
		judge: func(ctx context.Context, durables *censusDurables, batch []bus.CensusMessage) ([]censusCount, error) {
			return judgeCensusBatch(ctx, rig.deps, durables, batch)
		},
	}
	for _, option := range options {
		option(&cfg)
	}
	consumers := cfg.consumers
	if consumers == nil {
		var err error
		if consumers, err = bus.ConnectSessionConsumers([]string{cfg.consumersURL}, 0, nil, heldClient(t)...); err != nil {
			t.Fatalf("connect %s's session-consumer connection: %v", name, err)
		}
		t.Cleanup(consumers.Close)
	}
	gets, err := bus.Connect([]string{cfg.getsURL}, bus.WithName("census-"+name), answeredRequests(t))
	if err != nil {
		t.Fatalf("connect %s's client: %v", name, err)
	}
	t.Cleanup(func() { bustest.Close(t, gets) })
	h := &censusHolder{name: name, met: metrics.New(), logs: &cmdtest.LockedBuffer{}, gates: map[string]*censusGate{}, done: make(chan struct{}), listInterval: cfg.listInterval}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the census engine %s logged:\n%s", name, h.logs.String())
		}
	})
	h.store = openCensusStore(t, rig.ctx, cfg.storeURL)
	h.series = registerStreamCensusSeries(h.met, h.store)
	h.engine = newCensusFrontier(censusFrontierConfig{
		store: h.store, consumers: consumers, client: gets, judge: cfg.judge,
		logger:    logging.NewWithWriter("census-"+name, h.logs),
		pinnedTTL: cfg.pinnedTTL, listInterval: cfg.listInterval, requestWait: cfg.requestWait, retryWait: cfg.retryWait,
	})
	h.engine.observe = h.observe
	if cfg.listClock != nil {
		h.engine.listClock = cfg.listClock
	}
	atListRead := h.engine.atListRead
	h.engine.atListRead = func(ctx context.Context, list bus.ConsumerList) {
		h.listing = true
		defer func() { h.listing = false }()
		atListRead(ctx, list)
	}
	h.engine.readInfo = func(ctx context.Context) (bus.CensusInfo, error) {
		if !h.listing {
			return consumers.CensusInfo(ctx)
		}
		if answer := h.nextInfo.Swap(nil); answer != nil {
			return (*answer)(ctx, consumers.CensusInfo)
		}
		return consumers.CensusInfo(ctx)
	}
	return h
}

// start runs the holder's engine until the test ends, end or a kill at a gate.
func (h *censusHolder) start(t *testing.T) *censusHolder {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	h.cancel = cancel
	go func() {
		defer close(h.done)
		h.engine.run(ctx, h.series)
	}()
	t.Cleanup(func() { h.end(t) })
	return h
}

// startHolder is newHolder, started.
func (rig *frontierRig) startHolder(t *testing.T, name string, options ...holderOption) *censusHolder {
	t.Helper()
	return rig.newHolder(t, name, options...).start(t)
}

// holding starts the listener name and has it hold the count: it stores one message and waits
// until the engine has counted, committed and acknowledged it. It answers the holder and that
// message's sequence, the record's frontier.
func (rig *frontierRig) holding(t *testing.T, name string, options ...holderOption) (*censusHolder, uint64) {
	t.Helper()
	h := rig.startHolder(t, name, options...)
	first := rig.stored(t)
	h.acknowledged(t, first)
	return h, first
}

// end ends the holder's engine where it stands, with no drain, and waits for its goroutine.
func (h *censusHolder) end(t *testing.T) {
	t.Helper()
	h.cancel()
	testwait.Receive(t, "the census engine "+h.name+" to end", h.done)
}

// stop stops the holder as a listener's ordered shutdown does: the engine stops pulling, a batch it
// counted is committed and acknowledged, the messages of a batch whose commit could not be made are
// recorded, and its goroutine ends.
func (h *censusHolder) stop(t *testing.T) {
	t.Helper()
	h.engine.drain()
	h.end(t)
}

// ended waits for the engine's goroutine, which a kill at a gate ended.
func (h *censusHolder) ended(t *testing.T) {
	t.Helper()
	testwait.Receive(t, "the killed census engine "+h.name+" to end", h.done)
}

// observe is the engine's report of a boundary (censusFrontier.observe): it records the event, and
// waits at a gate the row armed on the boundary, which holds one reach.
func (h *censusHolder) observe(ctx context.Context, boundary string, census observedCensus) {
	h.events.Add(censusEvent{boundary: boundary, census: census})
	if boundary == barrierCensusBeforeFetch {
		h.fetches.Add(1)
	}
	h.mu.Lock()
	gate := h.gates[boundary]
	delete(h.gates, boundary)
	h.mu.Unlock()
	if gate == nil {
		return
	}
	gate.reached <- census
	select {
	case <-gate.released:
	case <-ctx.Done():
	}
	if gate.killed.Load() {
		runtime.Goexit()
	}
}

// hold arms a gate on the engine's next reach of boundary.
func (h *censusHolder) hold(boundary string) *censusGate {
	gate := &censusGate{boundary: boundary, reached: make(chan observedCensus, 1), released: make(chan struct{})}
	h.mu.Lock()
	h.gates[boundary] = gate
	h.mu.Unlock()
	return gate
}

// pausedBeforeFetch holds the engine before its next fetch and answers the gate once the engine
// waits there, with no fetch in flight: what the row stores before it opens the gate comes in the
// one batch of the fetch after it.
func (h *censusHolder) pausedBeforeFetch(t *testing.T) *censusGate {
	t.Helper()
	gate := h.hold(barrierCensusBeforeFetch)
	gate.await(t)
	return gate
}

// settled waits for the next batch the engine settles, and answers its report.
func (h *censusHolder) settled(t *testing.T) observedCensus {
	t.Helper()
	return testwait.Next(t, "the census engine "+h.name+" to settle a batch", &h.events, func(event censusEvent) bool {
		return event.boundary == observationCensusBatchSettled
	}).census
}

// acknowledged waits until the engine settles, acknowledged, a batch whose highest sequence is
// last, and answers its report.
func (h *censusHolder) acknowledged(t *testing.T, last uint64) observedCensus {
	t.Helper()
	return testwait.Next(t, fmt.Sprintf("the census engine %s to acknowledge a batch through sequence %d", h.name, last), &h.events, func(event censusEvent) bool {
		return event.boundary == observationCensusBatchSettled && event.census.End == censusEndAcknowledged && event.census.LastSeq == last
	}).census
}

// observed is how many stored messages the holder's series counted.
func (h *censusHolder) observed(t *testing.T) int {
	t.Helper()
	return censusObserved(t, h.met)
}

// resets is the holder's envoy_stream_census_resets_total.
func (h *censusHolder) resets(t *testing.T) float64 {
	t.Helper()
	return censusSample(t, h.met, streamCensusResetsMetric, streamCensusResetsMetric)
}

// uncounted is the envoy_stream_messages_uncounted_total sample the holder serves, and whether it
// serves one.
func (h *censusHolder) uncounted(t *testing.T) (float64, bool) {
	t.Helper()
	return listenertest.SampleOf(t, string(h.met.Text(censusstate.UncountedSeries)), censusstate.UncountedSeries)
}

// storeThrough has the holder's census store connect through url, a relay of the row's.
func storeThrough(url string) holderOption {
	return func(cfg *holderConfig) { cfg.storeURL = url }
}

// requestsWithin bounds each request of the holder's engine at wait, so one a relay leaves
// unanswered ends there.
func requestsWithin(wait time.Duration) holderOption {
	return func(cfg *holderConfig) { cfg.requestWait = wait }
}

// listingOn has the holder's list schedule run on fake, which the row moves (listDueNow).
func listingOn(fake *clocktest.Fake) holderOption {
	return func(cfg *holderConfig) { cfg.listClock = fake }
}

// pinnedFor has the holder make the census durable with ttl as its PinnedTTL and AckWait, so each
// of its fetches waits a third of ttl, and a pause of the row's keeps its pin as long as ttl.
func pinnedFor(ttl time.Duration) holderOption {
	return func(cfg *holderConfig) { cfg.pinnedTTL = ttl }
}

// pullingOn has the holder pull the census durable on consumers, a session-consumer connection the
// row drains.
func pullingOn(consumers *bus.SessionConsumers) holderOption {
	return func(cfg *holderConfig) { cfg.consumers = consumers }
}

// infoOnce has answer answer the engine's next read of the census durable's info made at a read
// of the consumer list, the tail rule's, in place of it; answer is handed the read, so it can
// make it.
func (h *censusHolder) infoOnce(answer func(ctx context.Context, read func(context.Context) (bus.CensusInfo, error)) (bus.CensusInfo, error)) {
	h.nextInfo.Store(&answer)
}

// listReads is the holder's envoy_stream_census_list_reads_total.
func (h *censusHolder) listReads(t *testing.T) float64 {
	t.Helper()
	return censusSample(t, h.met, streamCensusListReadsMetric, streamCensusListReadsMetric)
}

// listDueNow brings the holder's next list read due on fake, its list schedule's clock: once
// the read is armed there, the clock moves past it, so the engine reads the consumer list at its
// next pass of census-before-fetch, before its fetch.
func (h *censusHolder) listDueNow(t *testing.T, fake *clocktest.Fake) {
	t.Helper()
	fake.AwaitArmed(t, "the holder's next consumer-list read", 1)
	fake.Advance(h.listInterval)
}

// listTicked waits until the holder has made a consumer-list read past before reads and the
// passes that follow it are done: it has passed census-before-fetch since, which it does only
// once the list tick that read is over.
func (h *censusHolder) listTicked(t *testing.T, before float64) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the census engine %s to read the consumer list past %v reads", h.name, before), func() (float64, bool) {
		reads := h.listReads(t)
		return reads, reads > before
	})
	passed := h.fetches.Load()
	testwait.Until(t, "the census engine "+h.name+" to pass census-before-fetch after its list tick", func() (int64, bool) {
		fetches := h.fetches.Load()
		return fetches, fetches > passed
	})
}

// listReadNow has the holder read the consumer list and waits until that tick is over: it moves
// fake, the holder's list schedule's clock, past the next read until a read is made.
func (h *censusHolder) listReadNow(t *testing.T, fake *clocktest.Fake) {
	t.Helper()
	before := h.listReads(t)
	testwait.Until(t, "the census engine "+h.name+" to read the consumer list once its schedule's clock moves", func() (float64, bool) {
		fake.Advance(h.listInterval)
		reads := h.listReads(t)
		return reads, reads > before
	})
	h.listTicked(t, before)
}

// kvFrontierSubject is the subject a write of the census record is published on.
var kvFrontierSubject = testnats.KVSubject(bus.CensusBucket, censusstate.FrontierKey)

// S1. A holder at frontier F with nothing awaited takes a batch above F with holes between its
// messages: each message counts once; then one commit sets F to the batch's highest sequence and
// adds the holes to U; and only then is the batch acknowledged. The row holds the engine at
// census-before-commit, where the batch is counted and the record and the durable are as they
// were, and at census-after-commit, where the record is written and the batch still
// unacknowledged.
func TestABatchIsCountedThenCommittedThenAcknowledged(t *testing.T) {
	t.Parallel()
	rig := newFrontierRig(t)
	a, first := rig.holding(t, "a")
	requireCensusRecord(t, "with the holder's first message committed", rig.frontierRecord(t), first, nil, 0)

	fetch := a.pausedBeforeFetch(t)
	batch := rig.storedN(t, 5)
	rig.deleted(t, batch[1], batch[3])
	before := rig.frontierRecord(t)
	counted, recorded := a.hold(barrierCensusBeforeCommit), a.hold(barrierCensusAfterCommit)
	fetch.open()

	report := counted.await(t)
	if report.FirstSeq != batch[0] || report.LastSeq != batch[4] || report.Nonce != before.Record.Nonce {
		t.Fatalf("census-before-commit reports %+v, want the batch %d to %d over the record of nonce %s", report, batch[0], batch[4], before.Record.Nonce)
	}
	if got := a.observed(t); got != 4 {
		t.Fatalf("before its commit the holder has counted %d messages, want 4: its first and the batch's three", got)
	}
	if read := rig.frontierRecord(t); read.Revision != before.Revision {
		t.Fatalf("the record moved to revision %d before the batch's commit, want it at %d", read.Revision, before.Revision)
	}
	if info := rig.info(t); info.NumAckPending != 3 || info.AckFloor != first {
		t.Fatalf("before the batch's commit the durable holds %d unacknowledged above floor %d, want 3 above %d", info.NumAckPending, info.AckFloor, first)
	}
	counted.open()

	report = recorded.await(t)
	read := rig.frontierRecord(t)
	requireCensusRecord(t, "after the batch's commit", read, batch[4], nil, 2)
	if read.Revision != before.Revision+1 || report.Nonce != read.Record.Nonce {
		t.Fatalf("the batch was committed at revision %d with nonce %s, and census-after-commit reports %s; want one commit past revision %d, which the report names", read.Revision, read.Record.Nonce, report.Nonce, before.Revision)
	}
	if info := rig.info(t); info.NumAckPending != 3 {
		t.Fatalf("after the commit and before the acknowledgement the durable holds %d unacknowledged, want the batch's 3", info.NumAckPending)
	}
	recorded.open()

	if end := a.settled(t); end.End != censusEndAcknowledged || end.LastSeq != batch[4] {
		t.Fatalf("the batch settled as %+v, want it acknowledged through %d", end, batch[4])
	}
	rig.awaitAcknowledged(t, batch[4])
	if got := a.observed(t); got != 4 {
		t.Fatalf("the holder counted %d messages in all, want 4", got)
	}
}

// S2. A message at or below F that the awaited list does not hold counts nothing and is
// acknowledged: a holder killed after its commit and before its acknowledgement leaves the message
// unacknowledged, and the listener that gains the pin is handed it again.
func TestAMessageAtOrBelowTheFrontierCountsNothing(t *testing.T) {
	t.Parallel()
	rig := newFrontierRig(t)
	a := rig.startHolder(t, "a")
	recorded := a.hold(barrierCensusAfterCommit)
	message := rig.stored(t)
	recorded.await(t)
	recorded.kill()
	a.ended(t)
	requireCensusRecord(t, "with the killed holder's commit", rig.frontierRecord(t), message, nil, 0)
	if info := rig.info(t); info.NumAckPending != 1 {
		t.Fatalf("the holder killed before its acknowledgement left %d unacknowledged, want 1", info.NumAckPending)
	}

	b := rig.startHolder(t, "b")
	if end := b.settled(t); end.End != censusEndAcknowledged || end.FirstSeq != message || end.LastSeq != message {
		t.Fatalf("the next holder settled %+v, want the message %d acknowledged", end, message)
	}
	if got := b.observed(t); got != 0 {
		t.Fatalf("the next holder counted %d messages, want none of a message at the frontier", got)
	}
	rig.awaitAcknowledged(t, message)
	requireCensusRecord(t, "after the message came again", rig.frontierRecord(t), message, nil, 0)
}

// S3. A holder with a counted batch whose commit is refused, the revision having moved, and whose
// durable shows another listener pinned counts nothing more, acknowledges nothing and no longer
// holds the count. The other listener gained the pin while the first waited before its commit,
// and its start commit moved the revision.
func TestARefusedCommitEndsTheHold(t *testing.T) {
	t.Parallel()
	rig := newFrontierRig(t)
	a := rig.startHolder(t, "a")
	counted := a.hold(barrierCensusBeforeCommit)
	message := rig.stored(t)
	counted.await(t)

	b := rig.newHolder(t, "b")
	started := b.hold(barrierCensusAfterStart)
	b.start(t)
	started.await(t)
	moved := rig.frontierRecord(t)
	requireCensusRecord(t, "after the new holder's start commit", moved, message, []uint64{message}, 0)

	counted.open()
	if end := a.settled(t); end.End != censusEndDroppedAtRefusedCommit {
		t.Fatalf("the holder whose commit was refused settled its batch as %+v, want %s", end, censusEndDroppedAtRefusedCommit)
	}
	if got := a.observed(t); got != 1 {
		t.Fatalf("the holder counted %d messages, want the 1 it counted before its commit was refused", got)
	}
	if read := rig.frontierRecord(t); read.Revision != moved.Revision {
		t.Fatalf("the record moved to revision %d after the refused commit, want the new holder's %d", read.Revision, moved.Revision)
	}
	if info := rig.info(t); info.NumAckPending != 1 {
		t.Fatalf("after the refused commit the durable holds %d unacknowledged, want the batch's 1: nothing acknowledged", info.NumAckPending)
	}
	if lost := a.logs.Lines("the census no longer holds the count"); !strings.Contains(lost, "after a refused commit") {
		t.Fatalf("the holder whose commit was refused logged no loss of its hold: %q", lost)
	}

	started.open()
	b.acknowledged(t, message)
	if got := b.observed(t); got != 1 {
		t.Fatalf("the new holder counted %d messages, want the awaited 1", got)
	}
	requireCensusRecord(t, "after the new holder's count", rig.frontierRecord(t), message, nil, 0)
}

// S3b. A holder with a counted batch whose commit is refused while the durable still shows it
// pinned reads the record again, runs the start rule on it, and commits the batch on it: no
// message of the batch counts again, and the batch's hole counts once. The row moves the record's
// revision with a write of its own.
func TestARefusedCommitWhileStillPinnedRestartsFromTheRecord(t *testing.T) {
	t.Parallel()
	rig := newFrontierRig(t)
	a, first := rig.holding(t, "a")
	fetch := a.pausedBeforeFetch(t)
	batch := rig.storedN(t, 3)
	rig.deleted(t, batch[1])
	counted := a.hold(barrierCensusBeforeCommit)
	fetch.open()
	counted.await(t)

	read := rig.frontierRecord(t)
	requireCensusRecord(t, "before the row's own write", read, first, nil, 0)
	own, err := rig.admin.CommitFrontier(rig.ctx, read, censusstate.FrontierUpdate{Frontier: read.Record.Frontier, Awaited: read.Record.Awaited, Uncounted: read.Record.Uncounted})
	if err != nil || !own.Committed {
		t.Fatalf("the row's own write of the record = %+v, %v; want it committed", own, err)
	}
	counted.open()

	if end := a.settled(t); end.End != censusEndAcknowledged || end.LastSeq != batch[2] {
		t.Fatalf("the batch settled as %+v, want it acknowledged through %d", end, batch[2])
	}
	if got := a.observed(t); got != 3 {
		t.Fatalf("the holder counted %d messages, want 3: its first and the batch's two, none again", got)
	}
	final := rig.frontierRecord(t)
	requireCensusRecord(t, "after the batch was committed on the record read again", final, batch[2], nil, 1)
	if final.Revision != own.Revision+2 {
		t.Fatalf("the record is at revision %d, want two commits past the row's write at %d: the start rule's and the batch's", final.Revision, own.Revision)
	}
	rig.awaitAcknowledged(t, batch[2])
}

// passingAnswers passes on each answer relay holds, as soon as it holds it, until the row stops
// it: from then the relay keeps the answers of the writes that follow.
type passingAnswers struct {
	mu      sync.Mutex
	stopped bool
}

// passAnswers starts passing relay's held answers on.
func passAnswers(t *testing.T, relay *testnats.ReplyHoldRelay) *passingAnswers {
	p := &passingAnswers{}
	done := make(chan struct{})
	t.Cleanup(func() { close(done) })
	go func() {
		tick := time.NewTicker(time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
			}
			p.mu.Lock()
			if !p.stopped && relay.Held() {
				_ = relay.Release()
			}
			p.mu.Unlock()
		}
	}()
	return p
}

// stop has the relay keep every answer from here on.
func (p *passingAnswers) stop() {
	p.mu.Lock()
	p.stopped = true
	p.mu.Unlock()
}

// S4. A commit whose answer is lost is read back by its nonce. Where it landed, the batch is
// acknowledged and nothing is committed again; where it did not, it is committed again, once.
func TestALostCommitAnswerIsReadBackByItsNonce(t *testing.T) {
	t.Parallel()
	t.Run("the commit landed", func(t *testing.T) {
		t.Parallel()
		rig := newFrontierRig(t)
		relay := testnats.StartReplyHoldRelay(t, rig.url, kvFrontierSubject)
		passing := passAnswers(t, relay)
		a := rig.startHolder(t, "a", storeThrough(relay.URL()), requestsWithin(time.Second))
		counted := a.hold(barrierCensusBeforeCommit)
		message := rig.stored(t)
		counted.await(t)
		before := rig.frontierRecord(t)
		passing.stop()
		counted.open()

		testwait.Eventually(t, "the relay to hold the answer of the batch's commit", relay.Held)
		if end := a.settled(t); end.End != censusEndAcknowledged || end.LastSeq != message {
			t.Fatalf("the batch whose commit's answer was lost settled as %+v, want it acknowledged", end)
		}
		relay.Drop()
		read := rig.frontierRecord(t)
		requireCensusRecord(t, "after the commit was read back", read, message, nil, 0)
		if read.Revision != before.Revision+1 {
			t.Fatalf("the record is at revision %d, want the one commit past %d that landed", read.Revision, before.Revision)
		}
		if got := a.observed(t); got != 1 {
			t.Fatalf("the holder counted %d messages, want 1", got)
		}
		rig.awaitAcknowledged(t, message)
	})

	t.Run("the commit did not land", func(t *testing.T) {
		t.Parallel()
		rig := newFrontierRig(t)
		relay := testnats.StartUnansweredRelayOn(t, rig.url, kvFrontierSubject)
		a, first := rig.holding(t, "a", storeThrough(relay.URL()), requestsWithin(time.Second))
		fetch := a.pausedBeforeFetch(t)
		batch := rig.storedN(t, 3)
		rig.deleted(t, batch[1])
		counted := a.hold(barrierCensusBeforeCommit)
		fetch.open()
		counted.await(t)
		before := rig.frontierRecord(t)
		requireCensusRecord(t, "before the batch's commit", before, first, nil, 0)
		relay.Arm(1)
		counted.open()

		if end := a.settled(t); end.End != censusEndAcknowledged || end.LastSeq != batch[2] {
			t.Fatalf("the batch whose first commit never reached the server settled as %+v, want it acknowledged", end)
		}
		if sent := relay.Sent(); sent != 2 {
			t.Fatalf("the holder sent %d writes of the record, want 2: the one that was lost and the one that landed", sent)
		}
		read := rig.frontierRecord(t)
		requireCensusRecord(t, "after the commit was sent again", read, batch[2], nil, 1)
		if read.Revision != before.Revision+1 {
			t.Fatalf("the record is at revision %d, want one commit past %d", read.Revision, before.Revision)
		}
		if got := a.observed(t); got != 3 {
			t.Fatalf("the holder counted %d messages, want 3", got)
		}
		rig.awaitAcknowledged(t, batch[2])
	})
}

// A batch the holder counted and could not commit, every send of its commit having drawn no
// answer and none having landed, is left unacknowledged, and the record stays as it was. When the
// server delivers it again, the same listener records and acknowledges it, and observes none of
// its messages a second time: the batch counts once in its series though it was handed over
// twice.
//
// Where the stream removes one of the batch's messages before the server delivers the batch
// again, the same holder's start rule proves that removal, as a hole in (F, d] or as an awaited
// sequence the record holds, and commits it as counted: the message is in its histograms already,
// so it never grows U.
//
// Where the listener stops before the server delivers the batch again, its stop records the batch
// (censusFrontier.recordObserved) before the drain returns, observing none of it again, and the
// listener that takes the count next is handed the batch at or below the frontier and counts none
// of it.
func TestABatchWhoseCommitCouldNotBeMadeIsObservedOnce(t *testing.T) {
	t.Parallel()
	// leftUncommitted has a, held before a fetch, take a batch of the stored sequences batch, count
	// it, and leave it unacknowledged once none of the sends of its commit landed: it holds a
	// before its next fetch then, and answers that gate.
	leftUncommitted := func(t *testing.T, rig *frontierRig, a *censusHolder, relay *testnats.UnansweredRelay, fetch *censusGate, batch []uint64) *censusGate {
		t.Helper()
		counted := a.hold(barrierCensusBeforeCommit)
		fetch.open()
		counted.await(t)
		before := rig.frontierRecord(t)
		relay.Arm(censusCommitRounds)
		parked := a.hold(barrierCensusBeforeFetch)
		counted.open()
		if end := a.settled(t); end.End != censusEndLeft || end.LastSeq != batch[len(batch)-1] {
			t.Fatalf("the batch whose commit could not be made settled as %+v, want %s through %d", end, censusEndLeft, batch[len(batch)-1])
		}
		if sent := relay.Sent(); sent != censusCommitRounds {
			t.Fatalf("the holder sent the batch's commit %d times, want %d, each lost", sent, censusCommitRounds)
		}
		if read := rig.frontierRecord(t); read.Revision != before.Revision {
			t.Fatalf("the record moved to revision %d though no send of the commit landed, want it at %d", read.Revision, before.Revision)
		}
		parked.await(t)
		return parked
	}

	t.Run("delivered again", func(t *testing.T) {
		t.Parallel()
		rig := newFrontierRig(t)
		relay := testnats.StartUnansweredRelayOn(t, rig.url, kvFrontierSubject)
		a, first := rig.holding(t, "a", storeThrough(relay.URL()), requestsWithin(time.Second))
		fetch := a.pausedBeforeFetch(t)
		batch := rig.storedN(t, 3)
		rig.deleted(t, batch[1])
		leftUncommitted(t, rig, a, relay, fetch, []uint64{batch[0], batch[2]}).open()
		if got := a.observed(t); got != 3 {
			t.Fatalf("the holder counted %d messages, want 3: its first and the batch's two", got)
		}

		a.acknowledged(t, batch[2])
		if got := a.observed(t); got != 3 {
			t.Fatalf("the holder counted %d messages once the batch came again, want the same 3: sequences %d, %d and %d once each", got, first, batch[0], batch[2])
		}
		requireCensusRecord(t, "after the batch came again", rig.frontierRecord(t), batch[2], nil, 1)
		rig.awaitAcknowledged(t, batch[2])
	})

	t.Run("stopped before it is delivered again", func(t *testing.T) {
		t.Parallel()
		rig := newFrontierRig(t)
		relay := testnats.StartUnansweredRelayOn(t, rig.url, kvFrontierSubject)
		a, first := rig.holding(t, "a", storeThrough(relay.URL()), requestsWithin(time.Second))
		fetch := a.pausedBeforeFetch(t)
		batch := rig.storedN(t, 3)
		rig.deleted(t, batch[1])
		parked := leftUncommitted(t, rig, a, relay, fetch, []uint64{batch[0], batch[2]})
		requireCensusRecord(t, "with the batch left uncommitted", rig.frontierRecord(t), first, nil, 0)
		if info := rig.info(t); info.NumAckPending != 2 {
			t.Fatalf("before the stop the durable holds %d unacknowledged, want the batch's 2, delivered once and not again", info.NumAckPending)
		}

		// The listener's stop: the census stops pulling first (censusStore.stopCounting), so the
		// parked engine fetches nothing more, and the drain waits for what it owes.
		a.engine.stopPulling()
		parked.open()
		a.stop(t)
		requireCensusRecord(t, "after the stop", rig.frontierRecord(t), batch[2], nil, 1)
		if sent := relay.Sent(); sent != censusCommitRounds+1 {
			t.Fatalf("the holder sent the batch's commit %d times, want the %d lost and one at its stop", sent, censusCommitRounds)
		}
		if got := a.observed(t); got != 3 {
			t.Fatalf("the stopped holder counted %d messages, want 3: its first and the batch's two, none again", got)
		}

		b := rig.startHolder(t, "b")
		if end := b.acknowledged(t, batch[2]); end.FirstSeq != batch[0] {
			t.Fatalf("the next holder acknowledged %+v, want the batch %d to %d delivered again", end, batch[0], batch[2])
		}
		if got := b.observed(t); got != 0 {
			t.Fatalf("the next holder counted %d messages, want none of the batch the stop recorded", got)
		}
		requireCensusRecord(t, "after the next holder was handed the batch", rig.frontierRecord(t), batch[2], nil, 1)
		rig.awaitAcknowledged(t, batch[2])
	})

	t.Run("a message of it removed: a hole at the start rule", func(t *testing.T) {
		t.Parallel()
		rig := newFrontierRig(t)
		relay := testnats.StartUnansweredRelayOn(t, rig.url, kvFrontierSubject)
		a, first := rig.holding(t, "a", storeThrough(relay.URL()), requestsWithin(time.Second))
		fetch := a.pausedBeforeFetch(t)
		batch := rig.storedN(t, 3)
		parked := leftUncommitted(t, rig, a, relay, fetch, batch)
		requireCensusRecord(t, "with the batch left uncommitted", rig.frontierRecord(t), first, nil, 0)
		rig.deleted(t, batch[1])
		parked.open()

		a.acknowledged(t, batch[2])
		if got := a.observed(t); got != 4 {
			t.Fatalf("the holder counted %d messages, want 4: its first and the batch's three, each once", got)
		}
		requireCensusRecord(t, "after the start rule found the counted message removed", rig.frontierRecord(t), batch[2], nil, 0)
		rig.awaitAcknowledged(t, batch[2])
	})

	t.Run("a message of it removed: an awaited sequence at the start rule", func(t *testing.T) {
		t.Parallel()
		rig := newFrontierRig(t)
		relay := testnats.StartUnansweredRelayOn(t, rig.url, kvFrontierSubject)
		a := rig.newHolder(t, "a", storeThrough(relay.URL()), requestsWithin(time.Second))
		fetch := a.hold(barrierCensusBeforeFetch)
		a.start(t)
		fetch.await(t)
		batch := rig.storedN(t, 3)
		parked := leftUncommitted(t, rig, a, relay, fetch, batch)
		requireCensusRecord(t, "with the batch awaited by the pin gain's start and left uncommitted", rig.frontierRecord(t), batch[2], batch, 0)
		rig.deleted(t, batch[1])
		parked.open()

		a.acknowledged(t, batch[2])
		if got := a.observed(t); got != 3 {
			t.Fatalf("the holder counted %d messages, want the batch's 3, each once", got)
		}
		requireCensusRecord(t, "after the start rule found the counted message removed", rig.frontierRecord(t), batch[2], nil, 0)
		rig.awaitAcknowledged(t, batch[2])
	})

	t.Run("a message of it removed: the list read's removal pass before the start rule", func(t *testing.T) {
		t.Parallel()
		rig := newFrontierRig(t)
		relay := testnats.StartUnansweredRelayOn(t, rig.url, kvFrontierSubject)
		fake := clocktest.New(time.Now())
		// A read of the consumer list classifies only while the durable still pins the holder, and
		// the lost sends of the batch's commit alone outlast frontierTTL: the holder's pin, and the
		// batch's AckWait with it, last 15 s here.
		a := rig.newHolder(t, "a", storeThrough(relay.URL()), requestsWithin(time.Second), listingOn(fake), pinnedFor(15*time.Second))
		fetch := a.hold(barrierCensusBeforeFetch)
		a.start(t)
		fetch.await(t)
		batch := rig.storedN(t, 3)
		parked := leftUncommitted(t, rig, a, relay, fetch, batch)
		left := rig.frontierRecord(t)
		requireCensusRecord(t, "with the batch awaited by the pin gain's start and left uncommitted", left, batch[2], batch, 0)
		rig.deleted(t, batch[1])
		reads := a.listReads(t)
		a.listDueNow(t, fake)
		started := a.hold(barrierCensusAfterStart)
		parked.open()

		started.await(t)
		if got := a.listReads(t); got <= reads {
			t.Fatalf("the holder made %v consumer-list reads before its start rule ran again, want more than %v", got, reads)
		}
		read := rig.frontierRecord(t)
		requireCensusRecord(t, "once the removal pass and then the start rule ran", read, batch[2], []uint64{batch[0], batch[2]}, 0)
		if read.Revision != left.Revision+2 {
			t.Fatalf("the record is at revision %d once the start rule ran, want 2 commits past %d: the list read's removal pass and the start rule's", read.Revision, left.Revision)
		}
		started.open()
		a.acknowledged(t, batch[2])
		if got := a.observed(t); got != 3 {
			t.Fatalf("the holder counted %d messages, want the batch's 3, each once", got)
		}
		requireCensusRecord(t, "after the batch came again", rig.frontierRecord(t), batch[2], nil, 0)
		rig.awaitAcknowledged(t, batch[2])
	})
}

// Cancelling an idle census fetch must leave the HTTP stop window for the session-consumer
// drain, even when the census owes a record after a failed commit. A full unacknowledged batch
// prevents another delivery, and the next fetch waits longer than that window. The stop's commit
// is held so the test can inspect the fetch's reply subscription before the connection drains:
// it must already be gone, rather than left to an abandoned fetch goroutine.
func TestAStopDoesNotWaitForTheCensusFetchInFlight(t *testing.T) {
	t.Parallel()
	rig := newFrontierRig(t)
	relay := testnats.StartUnansweredRelayOn(t, rig.url, kvFrontierSubject)
	logs := &cmdtest.LockedBuffer{}
	logger := logging.NewWithWriter("census-stop", logs)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the stopped listener logged:\n%s", logs.String())
		}
	})
	delivery, err := connectSessionDelivery([]string{rig.url}, time.Hour, nil, logger, answeredRequests(t))
	if err != nil {
		t.Fatalf("connect the session-consumer connection: %v", err)
	}
	t.Cleanup(delivery.close)
	client, err := bus.Connect([]string{rig.url}, bus.WithName("census-stop"), answeredRequests(t))
	if err != nil {
		t.Fatalf("connect the listener's client: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	fetchWait := listenerStopHTTPGrace() + 5*time.Second
	a := rig.newHolder(t, "a", storeThrough(relay.URL()), requestsWithin(time.Second), pinnedFor(3*fetchWait), pullingOn(delivery.consumers))
	fetch := a.hold(barrierCensusBeforeFetch)
	a.start(t)
	fetch.await(t)
	// A full batch, which its fetch is handed at once rather than at the end of its wait.
	batch := rig.storedN(t, bus.CensusMaxAckPending)
	counted := a.hold(barrierCensusBeforeCommit)
	fetch.open()
	counted.await(t)
	relay.Arm(censusCommitRounds)
	parked := a.hold(barrierCensusBeforeFetch)
	counted.open()
	if end := a.settled(t); end.End != censusEndLeft || end.LastSeq != batch[len(batch)-1] {
		t.Fatalf("the batch whose commit could not be made settled as %+v, want %s through %d", end, censusEndLeft, batch[len(batch)-1])
	}
	parked.await(t)
	if sent := relay.Sent(); sent != censusCommitRounds {
		t.Fatalf("the listener sent the failed commit %d times, want %d lost sends", sent, censusCommitRounds)
	}
	watcher := testnats.Connect(t, rig.url)
	pulls, err := watcher.SubscribeSync("$JS.API.CONSUMER.MSG.NEXT." + bus.Stream + "." + bus.CensusDurable)
	if err != nil {
		t.Fatalf("subscribe to the census's pull requests: %v", err)
	}
	if err := watcher.FlushWithContext(rig.ctx); err != nil {
		t.Fatalf("flush the pull requests' subscription: %v", err)
	}
	parked.open()
	request, err := pulls.NextMsgWithContext(rig.ctx)
	if err != nil {
		t.Fatalf("read the census's next pull request: %v", err)
	}
	durable, err := rig.stream.Consumer(rig.ctx, bus.CensusDurable)
	if err != nil {
		t.Fatalf("read the census durable: %v", err)
	}
	testwait.Until(t, "the census's next fetch to wait at the server", func() (string, bool) {
		info, err := durable.Info(rig.ctx)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%d waiting, %d unacknowledged", info.NumWaiting, info.NumAckPending), info.NumWaiting == 1
	})
	release := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(release) }) })
	relay.HoldNext(release)

	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		stopListener(logger, listenerParts{
			server:   &http.Server{},
			client:   client,
			lane:     roleLane{forwards: newRoleForwarder(listenerDeliveryHandlerConfig{})},
			delivery: delivery,
			census:   &censusStore{store: a.store, frontier: a.engine, stop: make(chan struct{})},
		}, listenerLoops{})
	}()
	testwait.Until(t, "the stopping census to retry its commit", func() (int, bool) {
		sent := relay.Sent()
		return sent, sent == 1
	})
	// This answer follows the fetch's UNSUB on the same connection, so the server has processed it.
	if _, err := delivery.consumers.CensusInfo(rig.ctx); err != nil {
		t.Fatalf("flush the cancelled fetch's unsubscribe: %v", err)
	}
	subscriptions := testnats.Subscriptions(t, watcher, request.Reply)
	releaseOnce.Do(func() { close(release) })
	testwait.Receive(t, "the listener's stop to return", stopped)
	for _, warning := range []string{"session consumer connection closed without a drain", "session consumer connection drain error"} {
		if lines := logs.Lines(warning); lines != "" {
			t.Fatalf("the stop logged %q, want the session-consumer connection drained within the HTTP stop's budget: %s", warning, lines)
		}
	}
	if len(subscriptions) != 0 {
		t.Fatalf("the stopping census left its fetch subscribed before the session-consumer drain: %v", subscriptions)
	}
	requireCensusRecord(t, "after the stop", rig.frontierRecord(t), batch[len(batch)-1], nil, 0)
	if sent := relay.Sent(); sent != 1 {
		t.Fatalf("the listener sent its stop's commit %d times, want one", sent)
	}
}

// S5. A holder whose fetch began more than its wait and a second ago reads the durable before it
// counts: where the pinned client is another listener, the batch counts nothing and is not
// acknowledged, the listener no longer holds the count, and census-batch-settled reports the batch
// dropped. The row holds the first listener's judgment of its batch, the pause, until a second
// listener has gained the pin and counted the message.
func TestABatchAfterAPauseIsDroppedWhenThePinMoved(t *testing.T) {
	t.Parallel()
	rig := newFrontierRig(t)
	var pause atomic.Bool
	paused, resume := make(chan struct{}, 1), make(chan struct{})
	a, first := rig.holding(t, "a", func(cfg *holderConfig) {
		judge := cfg.judge
		cfg.judge = func(ctx context.Context, durables *censusDurables, batch []bus.CensusMessage) ([]censusCount, error) {
			if pause.Load() {
				paused <- struct{}{}
				select {
				case <-resume:
				case <-ctx.Done():
				}
			}
			return judge(ctx, durables, batch)
		}
	})
	pause.Store(true)
	message := rig.stored(t)
	testwait.Receive(t, "the first holder to be handed the message and pause before it counts", paused)
	pause.Store(false)

	b := rig.startHolder(t, "b")
	b.acknowledged(t, message)
	if got := b.observed(t); got != 1 {
		t.Fatalf("the listener that gained the pin counted %d messages, want 1", got)
	}
	moved := rig.frontierRecord(t)
	requireCensusRecord(t, "after the new holder's count", moved, message, nil, 0)

	close(resume)
	if end := a.settled(t); end.End != censusEndDroppedAtPinCheck || end.LastSeq != message {
		t.Fatalf("the paused holder settled its batch as %+v, want %s for the message %d", end, censusEndDroppedAtPinCheck, message)
	}
	if got := a.observed(t); got != 1 {
		t.Fatalf("the paused holder counted %d messages, want only the 1 before its pause (sequence %d)", got, first)
	}
	if read := rig.frontierRecord(t); read.Revision != moved.Revision {
		t.Fatalf("the record moved to revision %d after the paused holder resumed, want the new holder's %d", read.Revision, moved.Revision)
	}
	if lost := a.logs.Lines("the census no longer holds the count"); !strings.Contains(lost, "pin check") {
		t.Fatalf("the paused holder logged no loss of its hold at the pin check: %q", lost)
	}
}

// S6. A holder with a counted batch, paused past its pin, resumes and commits before the new
// holder's start commit has landed: its commit goes through and it acknowledges; the new holder's
// start commit is refused, it reads the record and counts none of the batch. The row holds the
// new holder's start commit in flight at a relay until the first holder has committed.
func TestACommitBeforeTheNewHoldersStartCountsTheBatchOnce(t *testing.T) {
	t.Parallel()
	rig := newFrontierRig(t)
	relay := testnats.StartUnansweredRelayOn(t, rig.url, kvFrontierSubject)
	a := rig.startHolder(t, "a")
	counted := a.hold(barrierCensusBeforeCommit)
	message := rig.stored(t)
	counted.await(t)

	b := rig.newHolder(t, "b", storeThrough(relay.URL()))
	release := make(chan struct{})
	relay.HoldNext(release)
	b.start(t)
	testwait.Until(t, "the new holder's start commit to be sent", func() (int, bool) {
		sent := relay.Sent()
		return sent, sent == 1
	})
	before := rig.frontierRecord(t)

	counted.open()
	if end := a.settled(t); end.End != censusEndAcknowledged || end.LastSeq != message {
		t.Fatalf("the first holder's batch settled as %+v, want it committed and acknowledged", end)
	}
	committed := rig.frontierRecord(t)
	requireCensusRecord(t, "after the first holder's commit", committed, message, nil, 0)
	if committed.Revision != before.Revision+1 {
		t.Fatalf("the first holder's commit left the record at revision %d, want one past %d", committed.Revision, before.Revision)
	}
	close(release)

	if end := b.settled(t); end.LastSeq != message || (end.End != censusEndAcknowledged && end.End != censusEndDroppedAtPinCheck) {
		t.Fatalf("the new holder settled %+v, want the message %d counted by neither: acknowledged, or dropped where its pin had lapsed meanwhile", end, message)
	}
	if got := b.observed(t); got != 0 {
		t.Fatalf("the new holder counted %d messages, want none of the batch the first holder committed", got)
	}
	if got := a.observed(t); got != 1 {
		t.Fatalf("the first holder counted %d messages, want 1", got)
	}
	requireCensusRecord(t, "after the new holder read the record", rig.frontierRecord(t), message, nil, 0)
	if sent := relay.Sent(); sent < 1 {
		t.Fatalf("UNKNOWN: the relay counted %d writes of the new holder's record", sent)
	}
}

// S7. A new holder finds the record's F below the durable's delivered sequence d, with two stored
// messages and 300 holes in (F, d]: its first commit awaits the two, sets F to d and adds 300 to
// U, once. The 300 were removed before any delivery, and an earlier holder was delivered the two
// and ended before it committed.
func TestTheStartRuleAwaitsOnlyTheStoredMessagesAndCountsEachHoleOnce(t *testing.T) {
	t.Parallel()
	rig := newFrontierRig(t)
	b := rig.newHolder(t, "b")
	fetch, started := b.hold(barrierCensusBeforeFetch), b.hold(barrierCensusAfterStart)
	b.start(t)
	fetch.await(t)
	requireCensusRecord(t, "at the new baseline", rig.frontierRecord(t), 0, nil, 0)

	rig.storedN(t, 300)
	rig.purged(t)
	kept := rig.storedN(t, 2)
	if earlier := rig.delivered(t, 2); !slices.Equal(earlier, kept) {
		t.Fatalf("the earlier holder was delivered %v, want the two stored messages %v", earlier, kept)
	}
	fetch.open()

	report := started.await(t)
	read := rig.frontierRecord(t)
	requireCensusRecord(t, "after the start commit", read, kept[1], kept, 300)
	if report.Nonce != read.Record.Nonce {
		t.Fatalf("census-after-start reports the nonce %s, want the start commit's %s", report.Nonce, read.Record.Nonce)
	}
	if got := b.observed(t); got != 0 {
		t.Fatalf("the new holder counted %d messages at census-after-start, want none yet", got)
	}
	started.open()

	b.acknowledged(t, kept[1])
	if got := b.observed(t); got != 2 {
		t.Fatalf("the new holder counted %d messages, want the 2 awaited", got)
	}
	requireCensusRecord(t, "after the awaited messages were counted", rig.frontierRecord(t), kept[1], nil, 300)
}

// S8. An awaited message delivered again after the AckWait counts once, and the commit takes it
// off the list. An earlier holder was delivered it and lost the pin; the new holder gains the pin
// by a later message, awaits the first at its start, and counts it when it comes back.
func TestAnAwaitedMessageCountsOnceWhenItComesBack(t *testing.T) {
	t.Parallel()
	rig := newFrontierRig(t)
	b := rig.newHolder(t, "b")
	fetch := b.hold(barrierCensusBeforeFetch)
	b.start(t)
	fetch.await(t)

	awaited := rig.stored(t)
	rig.delivered(t, 1)
	rig.unpinned(t)
	later := rig.stored(t)
	fetch.open()

	b.acknowledged(t, later)
	requireCensusRecord(t, "with the later message counted", rig.frontierRecord(t), later, []uint64{awaited}, 0)
	if got := b.observed(t); got != 1 {
		t.Fatalf("the holder counted %d messages, want 1 while the awaited one has not come back", got)
	}

	if end := b.settled(t); end.End != censusEndAcknowledged || end.FirstSeq != awaited || end.LastSeq != awaited {
		t.Fatalf("the holder settled %+v next, want the awaited message %d acknowledged", end, awaited)
	}
	if got := b.observed(t); got != 2 {
		t.Fatalf("the holder counted %d messages, want 2: the awaited one once", got)
	}
	requireCensusRecord(t, "after the awaited message came back", rig.frontierRecord(t), later, nil, 0)
	rig.awaitAcknowledged(t, later)
}

// awaitedAtAHolder has the listener b hold the count with three messages on the record's awaited
// list: an earlier holder was delivered them and ended before it committed them, and b gained the
// pin by a later message, which it counted. b's list schedule runs on fake, and b waits before
// its next fetch, so the server delivers the three to no one meanwhile. It answers b, the gate it
// waits at, the three and the later message, the record's frontier.
func (rig *frontierRig) awaitedAtAHolder(t *testing.T, fake *clocktest.Fake) (b *censusHolder, parked *censusGate, awaited []uint64, later uint64) {
	t.Helper()
	b = rig.newHolder(t, "b", listingOn(fake))
	fetch := b.hold(barrierCensusBeforeFetch)
	b.start(t)
	fetch.await(t)
	awaited = rig.storedN(t, 3)
	rig.delivered(t, 3)
	rig.unpinned(t)
	later = rig.stored(t)
	fetch.open()
	parked = b.hold(barrierCensusBeforeFetch)
	b.acknowledged(t, later)
	parked.await(t)
	requireCensusRecord(t, "with the later message counted and the earlier holder's awaited", rig.frontierRecord(t), later, awaited, 0)
	return b, parked, awaited, later
}

// S9. An awaited message the stream removed leaves the list at a read of the consumer list, and
// U grows by one for it, once: the holder's removal pass proves it removed with the start rule's
// proof. Each removal, an interior DeleteMsg and a purge, is then met by both paths, the removal
// pass and a start rule, in either order, and is classified once: the path that comes second
// finds it off the list.
func TestARemovedAwaitedMessageCountsUncountedOnce(t *testing.T) {
	t.Parallel()
	removals := []struct {
		name string
		// remove removes some of the three awaited sequences, and answers those it removed and
		// those the stream still holds.
		remove func(t *testing.T, rig *frontierRig, awaited []uint64) (removed, kept []uint64)
	}{
		{"an interior DeleteMsg", func(t *testing.T, rig *frontierRig, awaited []uint64) ([]uint64, []uint64) {
			rig.deleted(t, awaited[1])
			return awaited[1:2], []uint64{awaited[0], awaited[2]}
		}},
		{"a purge", func(t *testing.T, rig *frontierRig, awaited []uint64) ([]uint64, []uint64) {
			rig.purged(t, jetstream.WithPurgeSequence(awaited[2]))
			return awaited[:2], awaited[2:]
		}},
	}
	for _, removal := range removals {
		t.Run(removal.name+": the removal pass, then a start", func(t *testing.T) {
			t.Parallel()
			rig := newFrontierRig(t)
			fake := clocktest.New(time.Now())
			b, parked, awaited, later := rig.awaitedAtAHolder(t, fake)
			removed, kept := removal.remove(t, rig, awaited)
			b.listDueNow(t, fake)
			parked.open()

			b.acknowledged(t, kept[len(kept)-1])
			if got := b.observed(t); got != 1+len(kept) {
				t.Fatalf("the holder counted %d messages, want %d: the later one and the %d the stream kept", got, 1+len(kept), len(kept))
			}
			requireCensusRecord(t, "once the kept awaited messages came back", rig.frontierRecord(t), later, nil, uint64(len(removed)))
			b.stop(t)

			fakeC := clocktest.New(time.Now())
			c := rig.startHolder(t, "c", listingOn(fakeC))
			rig.unpinned(t)
			last := rig.stored(t)
			c.acknowledged(t, last)
			requireCensusRecord(t, "after the next holder's start", rig.frontierRecord(t), last, nil, uint64(len(removed)))
			c.listReadNow(t, fakeC)
			requireCensusRecord(t, "after the next holder's read of the consumer list", rig.frontierRecord(t), last, nil, uint64(len(removed)))
		})

		t.Run(removal.name+": a start, then the removal pass", func(t *testing.T) {
			t.Parallel()
			rig := newFrontierRig(t)
			b, _, awaited, later := rig.awaitedAtAHolder(t, clocktest.New(time.Now()))
			removed, kept := removal.remove(t, rig, awaited)
			b.end(t)

			fake := clocktest.New(time.Now())
			c := rig.newHolder(t, "c", listingOn(fake))
			started := c.hold(barrierCensusAfterStart)
			c.start(t)
			rig.unpinned(t)
			started.await(t)
			requireCensusRecord(t, "after the start that proved the removal", rig.frontierRecord(t), later, kept, uint64(len(removed)))
			started.open()

			c.acknowledged(t, kept[len(kept)-1])
			if got := c.observed(t); got != len(kept) {
				t.Fatalf("the holder counted %d messages, want the %d the stream kept", got, len(kept))
			}
			requireCensusRecord(t, "once the kept awaited messages came back", rig.frontierRecord(t), later, nil, uint64(len(removed)))
			c.listReadNow(t, fake)
			requireCensusRecord(t, "after the holder's read of the consumer list", rig.frontierRecord(t), later, nil, uint64(len(removed)))
		})
	}
}

// A listener whose pin moved while it waited between two fetches still takes itself for the
// holder until its next fetch, and its read of the consumer list then classifies nothing: the
// census durable's info it reads there, after the record, names the listener that took the pin.
// That listener has counted an awaited message, which the stream then removed, and holds it
// before its commit; a removal pass of the stale holder's on the new holder's start record would
// add the message to U, and the new holder's commit would record it as counted as well. The row
// holds the stale holder before its next fetch, with its next read of the consumer list due, and
// the new holder before its commit.
func TestAStaleHoldersReadOfTheConsumerListClassifiesNothing(t *testing.T) {
	t.Parallel()
	rig := newFrontierRig(t)
	fake := clocktest.New(time.Now())
	a := rig.newHolder(t, "a", listingOn(fake))
	fetch := a.hold(barrierCensusBeforeFetch)
	a.start(t)
	fetch.await(t)
	awaited := rig.stored(t)
	rig.delivered(t, 1)
	rig.unpinned(t)
	later := rig.stored(t)
	fetch.open()
	parked := a.hold(barrierCensusBeforeFetch)
	a.acknowledged(t, later)
	parked.await(t)
	requireCensusRecord(t, "with the earlier holder's message awaited", rig.frontierRecord(t), later, []uint64{awaited}, 0)

	rig.unpinned(t)
	b := rig.newHolder(t, "b")
	counted := b.hold(barrierCensusBeforeCommit)
	b.start(t)
	if report := counted.await(t); report.FirstSeq != awaited || report.LastSeq != awaited {
		t.Fatalf("the new holder waits before the commit of %+v, want the awaited message %d", report, awaited)
	}
	rig.deleted(t, awaited)
	before := rig.frontierRecord(t)
	requireCensusRecord(t, "with the new holder's start committed", before, later, []uint64{awaited}, 0)

	reads := a.listReads(t)
	a.listDueNow(t, fake)
	parked.open()
	a.listTicked(t, reads)
	read := rig.frontierRecord(t)
	requireCensusRecord(t, "after the stale holder's read of the consumer list", read, later, []uint64{awaited}, 0)
	if read.Revision != before.Revision {
		t.Fatalf("the stale holder's read of the consumer list moved the record to revision %d, want it at the new holder's start, %d", read.Revision, before.Revision)
	}

	counted.open()
	b.acknowledged(t, awaited)
	if got := b.observed(t); got != 1 {
		t.Fatalf("the new holder counted %d messages, want the awaited one", got)
	}
	requireCensusRecord(t, "after the new holder's commit", rig.frontierRecord(t), later, nil, 0)
}

// tailAtAHolder has the listener a hold the count, its list schedule on fake, with the frontier at
// the one message it counted, and waits before its next fetch. It answers a, the gate it waits
// at, and that message's sequence.
func (rig *frontierRig) tailAtAHolder(t *testing.T, fake *clocktest.Fake, options ...holderOption) (*censusHolder, *censusGate, uint64) {
	t.Helper()
	a, first := rig.holding(t, "a", append(options, listingOn(fake))...)
	return a, a.pausedBeforeFetch(t), first
}

// infoRead has the tail rule's next read of the census durable's info (infoOnce) made as ever,
// and hands what it read to the row on the channel answered.
func (h *censusHolder) infoRead() <-chan bus.CensusInfo {
	read := make(chan bus.CensusInfo, 1)
	h.infoOnce(func(ctx context.Context, readInfo func(context.Context) (bus.CensusInfo, error)) (bus.CensusInfo, error) {
		info, err := readInfo(ctx)
		if err == nil {
			read <- info
		}
		return info, err
	})
	return read
}

// publishing is a store of one message on frontierSubject that the engine's goroutine can make
// (storedOn calls t.Fatalf, which only the test's goroutine may), and the channel its answer
// comes on (storedBetween).
func (rig *frontierRig) publishing(t *testing.T) (func(ctx context.Context), <-chan publishAnswer) {
	t.Helper()
	data := marshalListenerEnvelope(t, listenerTestEnvelope(frontierSubject, "census-frontier-"+id.New()))
	answer := make(chan publishAnswer, 1)
	return func(ctx context.Context) {
		ack, err := rig.js.Publish(ctx, frontierSubject, data)
		if err != nil {
			answer <- publishAnswer{err: err}
			return
		}
		answer <- publishAnswer{sequence: ack.Sequence}
	}, answer
}

// publishAnswer is the stream sequence of the message a publishing store stored, or its error.
type publishAnswer struct {
	sequence uint64
	err      error
}

// storedBetween waits for the answer of a publishing store made inside the engine's read of the
// census durable, and answers the message's stream sequence, failing where it stored none.
func storedBetween(t *testing.T, stored <-chan publishAnswer) uint64 {
	t.Helper()
	answer := testwait.Receive(t, "the store of a message inside the engine's read of the census durable", stored)
	if answer.err != nil {
		t.Fatalf("store a message inside the engine's read of the census durable: %v", answer.err)
	}
	return answer.sequence
}

// S10. Messages the stream removed past the frontier before the census read them, with nothing
// stored after them, count at a read of the consumer list: with nothing pending or
// unacknowledged and the stream's last sequence L above F, the stream's leader answers that it
// holds no message in (F, L], so the holder commits F = L and grows U by L - F. A message stored
// later counts once, above L.
func TestTheTailRuleCountsAnUnreadRemovalAtTheTail(t *testing.T) {
	t.Parallel()
	rig := newFrontierRig(t)
	fake := clocktest.New(time.Now())
	a, fetch, _ := rig.tailAtAHolder(t, fake)
	removed := rig.storedN(t, 2)
	rig.deleted(t, removed...)
	before := rig.frontierRecord(t)
	reads := a.listReads(t)
	a.listDueNow(t, fake)
	fetch.open()

	a.listTicked(t, reads)
	read := rig.frontierRecord(t)
	requireCensusRecord(t, "after the read of the consumer list", read, removed[1], nil, 2)
	if read.Revision != before.Revision+1 {
		t.Fatalf("the record is at revision %d after the tail rule, want one commit past %d", read.Revision, before.Revision)
	}
	if got := a.observed(t); got != 1 {
		t.Fatalf("the holder counted %d messages, want its first alone", got)
	}

	later := rig.stored(t)
	a.acknowledged(t, later)
	requireCensusRecord(t, "after a later message was counted", rig.frontierRecord(t), later, nil, 2)
	if got := a.observed(t); got != 2 {
		t.Fatalf("the holder counted %d messages, want its first and the later one", got)
	}
}

// S11. With a message pending, or delivered and unacknowledged, the tail rule commits nothing at
// a read of the consumer list, though the stream removed a message past F: the durable's info it
// reads there shows the message, and the message's own batch counts it and the hole.
func TestTheTailRuleWaitsWhileAMessageIsPending(t *testing.T) {
	t.Parallel()
	t.Run("pending", func(t *testing.T) {
		t.Parallel()
		rig := newFrontierRig(t)
		fake := clocktest.New(time.Now())
		a, fetch, _ := rig.tailAtAHolder(t, fake)
		removed := rig.stored(t)
		pending := rig.stored(t)
		rig.deleted(t, removed)
		before := rig.frontierRecord(t)
		info := a.infoRead()
		a.listDueNow(t, fake)
		fetch.open()

		if read := testwait.Receive(t, "the tail rule's read of the census durable", info); read.NumPending != 1 {
			t.Fatalf("the tail rule read the durable with %d pending, want the 1 stored message", read.NumPending)
		}
		a.acknowledged(t, pending)
		read := rig.frontierRecord(t)
		requireCensusRecord(t, "after the pending message's batch", read, pending, nil, 1)
		if read.Revision != before.Revision+1 {
			t.Fatalf("the record is at revision %d, want the batch's one commit past %d and no tail commit", read.Revision, before.Revision)
		}
		if got := a.observed(t); got != 2 {
			t.Fatalf("the holder counted %d messages, want its first and the pending one", got)
		}
	})

	t.Run("unacknowledged", func(t *testing.T) {
		t.Parallel()
		rig := newFrontierRig(t)
		fake := clocktest.New(time.Now())
		var notReady atomic.Bool
		a, fetch, _ := rig.tailAtAHolder(t, fake, func(cfg *holderConfig) {
			judge := cfg.judge
			cfg.judge = func(ctx context.Context, durables *censusDurables, batch []bus.CensusMessage) ([]censusCount, error) {
				if notReady.Load() {
					return nil, errCensusNotReady
				}
				return judge(ctx, durables, batch)
			}
		})
		notReady.Store(true)
		removed := rig.stored(t)
		message := rig.stored(t)
		rig.deleted(t, removed)
		before := rig.frontierRecord(t)
		fetch.open()
		left := a.hold(barrierCensusBeforeFetch)
		if end := a.settled(t); end.End != censusEndLeft || end.LastSeq != message {
			t.Fatalf("the batch judged not ready settled as %+v, want %s through %d", end, censusEndLeft, message)
		}
		left.await(t)
		notReady.Store(false)
		info := a.infoRead()
		a.listDueNow(t, fake)
		left.open()

		if read := testwait.Receive(t, "the tail rule's read of the census durable", info); read.NumAckPending != 1 {
			t.Fatalf("the tail rule read the durable with %d unacknowledged, want the 1 left", read.NumAckPending)
		}
		a.acknowledged(t, message)
		read := rig.frontierRecord(t)
		requireCensusRecord(t, "after the left message came again", read, message, nil, 1)
		if read.Revision != before.Revision+2 {
			t.Fatalf("the record is at revision %d, want two commits past %d, the start rule's and the batch's, and no tail commit", read.Revision, before.Revision)
		}
		if got := a.observed(t); got != 2 {
			t.Fatalf("the holder counted %d messages, want its first and the left one", got)
		}
	})
}

// S15. The tail rule reads the stream's last sequence L before the durable's info, so a message
// stored between the two reads shows as pending and blocks it: no tail commit, though the stream
// removed a message in (F, L], and the message's own batch counts it and the hole.
func TestTheTailRuleReadsTheLastSequenceFirst(t *testing.T) {
	t.Parallel()
	rig := newFrontierRig(t)
	fake := clocktest.New(time.Now())
	a, fetch, _ := rig.tailAtAHolder(t, fake)
	removed := rig.stored(t)
	rig.deleted(t, removed)
	before := rig.frontierRecord(t)
	publish, stored := rig.publishing(t)
	info := make(chan bus.CensusInfo, 1)
	a.infoOnce(func(ctx context.Context, read func(context.Context) (bus.CensusInfo, error)) (bus.CensusInfo, error) {
		publish(ctx)
		answer, err := read(ctx)
		if err == nil {
			info <- answer
		}
		return answer, err
	})
	a.listDueNow(t, fake)
	fetch.open()

	between := storedBetween(t, stored)
	if read := testwait.Receive(t, "the tail rule's read of the census durable", info); read.NumPending != 1 {
		t.Fatalf("the tail rule read the durable with %d pending, want the message stored after its read of L", read.NumPending)
	}
	a.acknowledged(t, between)
	read := rig.frontierRecord(t)
	requireCensusRecord(t, "after the batch of the message stored between the reads", read, between, nil, 1)
	if read.Revision != before.Revision+1 {
		t.Fatalf("the record is at revision %d, want the batch's one commit past %d and no tail commit", read.Revision, before.Revision)
	}
	if got := a.observed(t); got != 2 {
		t.Fatalf("the holder counted %d messages, want its first and the one stored between the reads", got)
	}
}

// S19. The consumer's counts are a hint: where the durable's info the tail rule reads is an older
// snapshot that shows nothing pending while the stream holds a message in (F, L], the stream
// leader's next-message get finds it, so F does not move and U does not grow, and the message
// counts once when it is delivered. Where the next stored message is above L, only the removed
// prefix through L is committed.
func TestTheTailRuleDoesNotClassifyAStoredMessageFromStaleConsumerInfo(t *testing.T) {
	t.Parallel()
	t.Run("a stored message in (F, L]", func(t *testing.T) {
		t.Parallel()
		rig := newFrontierRig(t)
		fake := clocktest.New(time.Now())
		a, fetch, _ := rig.tailAtAHolder(t, fake)
		stale := rig.info(t)
		removed := rig.stored(t)
		message := rig.stored(t)
		rig.deleted(t, removed)
		before := rig.frontierRecord(t)
		served := make(chan struct{}, 1)
		a.infoOnce(func(context.Context, func(context.Context) (bus.CensusInfo, error)) (bus.CensusInfo, error) {
			served <- struct{}{}
			return stale, nil
		})
		a.listDueNow(t, fake)
		fetch.open()

		testwait.Receive(t, "the tail rule to read the older snapshot of the census durable", served)
		a.acknowledged(t, message)
		read := rig.frontierRecord(t)
		requireCensusRecord(t, "after the stored message was delivered", read, message, nil, 1)
		if read.Revision != before.Revision+1 {
			t.Fatalf("the record is at revision %d, want the batch's one commit past %d and no tail commit", read.Revision, before.Revision)
		}
		if got := a.observed(t); got != 2 {
			t.Fatalf("the holder counted %d messages, want its first and the stored one, once", got)
		}
	})

	t.Run("the next stored message above L", func(t *testing.T) {
		t.Parallel()
		rig := newFrontierRig(t)
		fake := clocktest.New(time.Now())
		a, fetch, _ := rig.tailAtAHolder(t, fake)
		stale := rig.info(t)
		removed := rig.stored(t)
		rig.deleted(t, removed)
		before := rig.frontierRecord(t)
		publish, stored := rig.publishing(t)
		a.infoOnce(func(ctx context.Context, _ func(context.Context) (bus.CensusInfo, error)) (bus.CensusInfo, error) {
			publish(ctx)
			return stale, nil
		})
		a.listDueNow(t, fake)
		fetch.open()

		above := storedBetween(t, stored)
		a.acknowledged(t, above)
		read := rig.frontierRecord(t)
		requireCensusRecord(t, "after the message above L was counted", read, above, nil, 1)
		if read.Revision != before.Revision+2 {
			t.Fatalf("the record is at revision %d, want two commits past %d: the tail rule's through L = %d and the batch's", read.Revision, before.Revision, removed)
		}
		if got := a.observed(t); got != 2 {
			t.Fatalf("the holder counted %d messages, want its first and the one above L, once", got)
		}
	})
}

// S12. A listener that held the pin, lost it and gains it again reads the record again, so it
// counts no false hole: the message another holder committed meanwhile is at or below the
// frontier it reads, where the frontier it last wrote would put that message among the holes of
// its next batch.
func TestAListenerThatRegainsThePinReadsTheFrontierAgain(t *testing.T) {
	t.Parallel()
	rig := newFrontierRig(t)
	a, first := rig.holding(t, "a")
	fetch := a.pausedBeforeFetch(t)

	b := rig.startHolder(t, "b")
	rig.unpinned(t)
	second := rig.stored(t)
	b.acknowledged(t, second)
	requireCensusRecord(t, "with the second holder's count", rig.frontierRecord(t), second, nil, 0)
	b.stop(t)

	rig.unpinned(t)
	third := rig.stored(t)
	fetch.open()
	a.acknowledged(t, third)

	requireCensusRecord(t, "after the first holder regained the pin", rig.frontierRecord(t), third, nil, 0)
	if got, other := a.observed(t), b.observed(t); got != 2 || other != 1 {
		t.Fatalf("the listeners counted %d and %d messages, want 2 (sequences %d and %d) and 1 (sequence %d)", got, other, first, third, second)
	}
	if gains := strings.Count(a.logs.Lines("the census holds the count"), "\n"); gains != 2 {
		t.Fatalf("the first listener logged %d pin gains, want 2:\n%s", gains, a.logs.String())
	}
}

// S14. With no record and no census durable a listener writes the record first, at the key's
// first revision, with F = max(FirstSeq, 1) - 1, U = 0 and nothing awaited, and only then makes
// the durable; it counts no reset and logs a new baseline, never a first deployment. Only the
// prefix the stream had removed below FirstSeq is left out: a removal above it counts in U. A
// start that ended between the write and the make leaves a record and no durable: the next start
// makes the durable. And where a record stands and the durable is made anew, each message at or
// below F comes again and counts nothing.
func TestTheFirstDeploymentWritesTheRecordBeforeTheDurable(t *testing.T) {
	t.Parallel()
	rig := newFrontierRig(t)
	stored := rig.storedN(t, 5)
	rig.purged(t, jetstream.WithPurgeSequence(stored[2]))
	rig.deleted(t, stored[3])

	relay := testnats.StartUnansweredRelayOn(t, rig.url, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+bus.CensusDurable)
	relay.HoldNext(make(chan struct{}))
	a := rig.startHolder(t, "a", func(cfg *holderConfig) { cfg.consumersURL = relay.URL() })
	testwait.Until(t, "the first listener to send the durable's make", func() (int, bool) {
		sent := relay.Sent()
		return sent, sent == 1
	})
	first := rig.frontierRecord(t)
	requireCensusRecord(t, "the first record", first, stored[2]-1, nil, 0)
	if first.Revision != 1 || first.Record.BaselineSequence != stored[2] || first.Record.BaselineWrittenAt.IsZero() {
		t.Fatalf("the first record is at revision %d with baseline sequence %d written at %s; want the key's first revision, the stream's first sequence %d and a write time",
			first.Revision, first.Record.BaselineSequence, first.Record.BaselineWrittenAt, stored[2])
	}
	if _, err := rig.consumers.CensusInfo(rig.ctx); !errors.Is(err, bus.ErrCensusConsumerNotFound) {
		t.Fatalf("with the record written and the durable's make still in flight, the durable's info answers %v; want no census durable", err)
	}
	if baseline := a.logs.Lines("census new baseline"); !strings.Contains(baseline, `"baseline_sequence":`+strconv.FormatUint(stored[2], 10)) || !strings.Contains(baseline, `"baseline_written_at"`) {
		t.Fatalf("the first listener logged no new baseline with its sequence and write time: %q", baseline)
	}
	if logs := a.logs.String(); strings.Contains(logs, "first deployment") || strings.Contains(logs, "recovered") {
		t.Fatalf("the first listener claims a first deployment or a recovered history:\n%s", logs)
	}
	a.end(t)

	b := rig.startHolder(t, "b")
	b.acknowledged(t, stored[4])
	if got := b.observed(t); got != 2 {
		t.Fatalf("the next start counted %d messages, want the 2 the stream holds", got)
	}
	counted := rig.frontierRecord(t)
	requireCensusRecord(t, "after the next start counted the stream", counted, stored[4], nil, 1)
	if counted.Record.BaselineSequence != first.Record.BaselineSequence || !counted.Record.BaselineWrittenAt.Equal(first.Record.BaselineWrittenAt) {
		t.Fatalf("the record's baseline is %d written at %s after ordinary commits, want the first record's %d at %s",
			counted.Record.BaselineSequence, counted.Record.BaselineWrittenAt, first.Record.BaselineSequence, first.Record.BaselineWrittenAt)
	}
	if resets := a.resets(t) + b.resets(t); resets != 0 {
		t.Fatalf("the listeners counted %v resets, want none for a new baseline", resets)
	}
	rig.awaitAcknowledged(t, stored[4])
	b.stop(t)

	if err := rig.js.DeleteConsumer(rig.ctx, bus.Stream, bus.CensusDurable); err != nil {
		t.Fatalf("delete the census durable: %v", err)
	}
	c := rig.startHolder(t, "c")
	c.acknowledged(t, stored[4])
	if got := c.observed(t); got != 0 {
		t.Fatalf("with the record standing and the durable made anew, the listener counted %d messages, want none at or below the frontier", got)
	}
	requireCensusRecord(t, "after the durable was made anew", rig.frontierRecord(t), stored[4], nil, 1)
}

// S16. A record with F = d and an awaited message that no later commit counted, as a holder that
// made its start commit and ended leaves it, is kept by the next start: the message stays on the
// awaited list though (F, d] holds none of it, and counts once when it comes again.
func TestTheStartRuleKeepsTheRecordedAwaitedList(t *testing.T) {
	t.Parallel()
	rig := newFrontierRig(t)
	a := rig.newHolder(t, "a")
	fetch, started := a.hold(barrierCensusBeforeFetch), a.hold(barrierCensusAfterStart)
	a.start(t)
	fetch.await(t)
	message := rig.stored(t)
	rig.delivered(t, 1)
	fetch.open()
	started.await(t)
	requireCensusRecord(t, "after the first holder's start commit", rig.frontierRecord(t), message, []uint64{message}, 0)
	started.kill()
	a.ended(t)

	b := rig.newHolder(t, "b")
	again := b.hold(barrierCensusAfterStart)
	b.start(t)
	again.await(t)
	requireCensusRecord(t, "after the next holder's start commit", rig.frontierRecord(t), message, []uint64{message}, 0)
	again.open()

	b.acknowledged(t, message)
	if got := b.observed(t); got != 1 {
		t.Fatalf("the next holder counted %d messages, want the awaited message once", got)
	}
	requireCensusRecord(t, "after the awaited message was counted", rig.frontierRecord(t), message, nil, 0)
}

// S17. With no record and the census durable present, each of two listeners starts a new count,
// one at a commit that finds no record and one at its start rule, and one write wins at the key's
// first revision in the new bucket: its frontier runs from the durable's floor a to its delivered
// sequence d, its uncounted total is the sequences of (a, d] the stream no longer holds, and the
// winner's counted batch is recorded and not awaited. The winner alone counts a reset, and the
// other reads the record. The row holds both new-count writes in flight, each at a proxy, and
// lets the first listener's through first.
func TestALostRecordStartsANewCountAndCountsTheReset(t *testing.T) {
	t.Parallel()
	rig := newFrontierRig(t)
	proxyA, proxyB := testnats.StartProxy(t, rig.url), testnats.StartProxy(t, rig.url)
	a, first := rig.holding(t, "a", storeThrough(proxyA.URL()))
	b := rig.newHolder(t, "b", storeThrough(proxyB.URL()))
	idle := b.hold(barrierCensusBeforeFetch)
	b.start(t)
	idle.await(t)

	fetch := a.pausedBeforeFetch(t)
	batch := rig.storedN(t, 3)
	rig.deleted(t, batch[1])
	counted := a.hold(barrierCensusBeforeCommit)
	fetch.open()
	counted.await(t)

	if err := rig.harness.client.JS().DeleteKeyValue(bus.CensusBucket); err != nil {
		t.Fatalf("delete the census bucket: %v", err)
	}
	// A write of the record fenced on revision 0 is a new count's, in the bucket created again.
	const atRevisionZero = "Nats-Expected-Last-Subject-Sequence: 0\r\n"
	heldA, heldB := proxyA.Withhold(kvFrontierSubject, atRevisionZero), proxyB.Withhold(kvFrontierSubject, atRevisionZero)
	t.Cleanup(heldA.Release)
	t.Cleanup(heldB.Release)
	counted.open()
	testwait.Receive(t, "the first listener's new count, begun at its commit that found no record, to be sent", heldA.Held())

	rig.unpinned(t)
	last := rig.stored(t)
	idle.open()
	testwait.Receive(t, "the second listener's new count, begun at its start rule, to be sent", heldB.Held())

	heldA.Release()
	if end := a.settled(t); end.End != censusEndRecordedInNewCount || end.LastSeq != batch[2] {
		t.Fatalf("the first listener's batch settled as %+v, want %s through %d", end, censusEndRecordedInNewCount, batch[2])
	}
	won := rig.frontierRecord(t)
	requireCensusRecord(t, "the new count that won", won, batch[2], nil, 1)
	if won.Revision != 1 || won.Record.BaselineSequence != first {
		t.Fatalf("the new count is at revision %d with baseline sequence %d, want the new bucket's first revision and the durable's floor %d", won.Revision, won.Record.BaselineSequence, first)
	}

	heldB.Release()
	b.acknowledged(t, last)
	if resets, other := a.resets(t), b.resets(t); resets != 1 || other != 0 {
		t.Fatalf("the listeners counted %v and %v resets, want 1 on the winner alone", resets, other)
	}
	final := rig.frontierRecord(t)
	requireCensusRecord(t, "after the second listener read the record", final, last, nil, 1)
	if final.Record.BaselineSequence != first || !final.Record.BaselineWrittenAt.Equal(won.Record.BaselineWrittenAt) {
		t.Fatalf("the record's baseline is %d written at %s, want the winner's %d at %s", final.Record.BaselineSequence, final.Record.BaselineWrittenAt, first, won.Record.BaselineWrittenAt)
	}
	if got, other := a.observed(t), b.observed(t); got != 3 || other != 1 {
		t.Fatalf("the listeners counted %d and %d messages, want 3 and 1", got, other)
	}
}

// S18. A listener that does not hold the count serves U from the record. Once the bucket is
// created again it serves no uncounted sample while the new incarnation holds no record, and
// then the new record's U, which the holder writes at its next commit, never the lost record's.
func TestANonHolderServesTheNewRecordAfterALoss(t *testing.T) {
	t.Parallel()
	rig := newFrontierRig(t)
	a, _ := rig.holding(t, "a")
	fetch := a.pausedBeforeFetch(t)
	batch := rig.storedN(t, 3)
	rig.deleted(t, batch[0], batch[1])
	fetch.open()
	a.acknowledged(t, batch[2])
	requireCensusRecord(t, "the record before the loss", rig.frontierRecord(t), batch[2], nil, 2)

	b := rig.startHolder(t, "b")
	served := func(what string, holds func(value float64, served bool) bool) {
		t.Helper()
		testwait.Until(t, "the listener that does not hold the count to serve "+what, func() (string, bool) {
			value, ok := b.uncounted(t)
			return fmt.Sprintf("%v (served: %t)", value, ok), holds(value, ok)
		})
	}
	served("the record's uncounted total, 2", func(value float64, ok bool) bool { return ok && value == 2 })

	legacy := rig.harness.client.JS()
	if err := legacy.DeleteKeyValue(bus.CensusBucket); err != nil {
		t.Fatalf("delete the census bucket: %v", err)
	}
	testnats.RecreateKeyValue(t, legacy, &natsgo.KeyValueConfig{Bucket: bus.CensusBucket, History: 1, Storage: natsgo.FileStorage, Replicas: 1})
	served("no uncounted sample while the new bucket holds no record", func(_ float64, ok bool) bool { return !ok })
	if read, err := rig.admin.ReadFrontier(rig.ctx); err != nil || read.Record != nil {
		t.Fatalf("the new bucket's record reads %+v, %v; want none before the holder's next commit", read, err)
	}

	later := rig.stored(t)
	if end := a.settled(t); end.End != censusEndRecordedInNewCount || end.LastSeq != later {
		t.Fatalf("the holder's next batch settled as %+v, want %s through %d", end, censusEndRecordedInNewCount, later)
	}
	fresh := rig.frontierRecord(t)
	requireCensusRecord(t, "the new record", fresh, later, nil, 0)
	if fresh.Record.BaselineSequence != batch[2] {
		t.Fatalf("the new record's baseline sequence is %d, want the durable's floor %d", fresh.Record.BaselineSequence, batch[2])
	}
	served("the new record's uncounted total, 0", func(value float64, ok bool) bool { return ok && value == 0 })
	if resets, other := a.resets(t), b.resets(t); resets != 1 || other != 0 {
		t.Fatalf("the listeners counted %v and %v resets, want 1 on the holder alone", resets, other)
	}
}

// S20. After a move of the census durable's leader the holder's fetch carries its former pin id,
// and the server answers 423: the engine takes it as a loss of its hold and nothing more. It
// gets a new pin at its next fetch, runs the start rule and goes on counting; it neither ends nor
// logs an error.
func TestTheCensusContinuesAfterAPinIDMismatch(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	url := cluster.Servers[0].URL()
	client, err := bus.ConnectOwningStream(cluster.URLs(), heldClient(t, bus.WithReplicas(3))...)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	rig := frontierRigOver(t, newKnownSessionRigOn(t, client, url))
	a, first := rig.holding(t, "a")
	pinned := rig.info(t).PinnedClientID
	if pinned == "" {
		t.Fatalf("UNKNOWN: the durable pins no client though the holder counted the message %d", first)
	}

	cluster.StepDownConsumer(t, testnats.Connect(t, url), bus.Stream, bus.CensusDurable)
	second := rig.stored(t)
	a.acknowledged(t, second)

	testwait.Until(t, "the durable to pin the holder anew, under another pin id", func() (string, bool) {
		info, err := rig.consumers.CensusInfo(rig.ctx)
		return fmt.Sprintf("%+v (%v)", info, err), err == nil && info.PinnedClientID != "" && info.PinnedClientID != pinned
	})
	requireCensusRecord(t, "after the leader's move", rig.frontierRecord(t), second, nil, 0)
	if got := a.observed(t); got != 2 {
		t.Fatalf("the holder counted %d messages across the leader's move, want 2", got)
	}
	if lost := a.logs.Lines("the census no longer holds the count"); !strings.Contains(lost, "no longer pins this listener's pin id") {
		t.Fatalf("the holder logged no loss of its hold at the server's 423:\n%s", a.logs.String())
	}
	if logs := a.logs.String(); strings.Contains(logs, `"level":"ERROR"`) {
		t.Fatalf("the holder logged an error across the leader's move:\n%s", logs)
	}
	select {
	case <-a.done:
		t.Fatal("the holder's engine ended at the pin id mismatch")
	default:
	}
}

// removedAwaitedBeforeAFullBatch is the recovery setup of S21 and S22: a holder is delivered
// three messages an earlier holder never committed, makes its start commit, which awaits them,
// and ends; an interior DeleteMsg and a purge then remove all three; and 256 new messages, a full
// batch, are stored for the next pin gain. It answers the three awaited sequences and the 256.
func (rig *frontierRig) removedAwaitedBeforeAFullBatch(t *testing.T) (awaited, full []uint64) {
	t.Helper()
	a := rig.newHolder(t, "a")
	fetch, started := a.hold(barrierCensusBeforeFetch), a.hold(barrierCensusAfterStart)
	a.start(t)
	fetch.await(t)
	awaited = rig.storedN(t, 3)
	rig.delivered(t, 3)
	fetch.open()
	started.await(t)
	requireCensusRecord(t, "after the stopped holder's start commit", rig.frontierRecord(t), awaited[2], awaited, 0)
	started.kill()
	a.ended(t)

	rig.deleted(t, awaited[1])
	rig.purged(t, jetstream.WithPurgeSequence(awaited[2]+1))
	return awaited, rig.storedN(t, bus.CensusMaxAckPending)
}

// S21. A holder that stopped after its start commit left awaited sequences on the record, which
// a purge and an interior DeleteMsg then removed, and a full batch of 256 is pending at the next
// pin gain. The new start reconciles first: its one commit takes the proved removals off the
// list, adds each once to U and joins the 256 new sequences, at the record's bound. A later read
// of the consumer list adds none again.
func TestAStartReconcilesRemovedAwaitedMessagesBeforeJoiningAFullBatch(t *testing.T) {
	t.Parallel()
	rig := newFrontierRig(t)
	_, full := rig.removedAwaitedBeforeAFullBatch(t)
	last := full[len(full)-1]

	b := rig.newHolder(t, "b", func(cfg *holderConfig) { cfg.listInterval = time.Second })
	started := b.hold(barrierCensusAfterStart)
	b.start(t)
	started.await(t)
	requireCensusRecord(t, "after the start that reconciled first", rig.frontierRecord(t), last, full, 3)
	if got := b.observed(t); got != 0 {
		t.Fatalf("the new holder counted %d messages at census-after-start, want none yet", got)
	}
	started.open()

	b.acknowledged(t, last)
	if got := b.observed(t); got != len(full) {
		t.Fatalf("the new holder counted %d messages, want the batch's %d", got, len(full))
	}
	requireCensusRecord(t, "after the full batch was counted", rig.frontierRecord(t), last, nil, 3)
	reads := censusSample(t, b.met, streamCensusListReadsMetric, streamCensusListReadsMetric)
	testwait.Until(t, "the holder's next read of the consumer list", func() (float64, bool) {
		now := censusSample(t, b.met, streamCensusListReadsMetric, streamCensusListReadsMetric)
		return now, now > reads
	})
	requireCensusRecord(t, "after a later read of the consumer list", rig.frontierRecord(t), last, nil, 3)
}

// S22. In the same recovery setup, the stream get that would prove whether a recorded awaited
// sequence remains draws no answer: the start proves nothing, so the record, F and U stay as they
// were, the awaited sequences stay on the list, and the new batch is neither observed nor
// acknowledged. Once the reads answer again, the start reconciles and the batch counts, as in
// S21.
func TestAStartWithAnUnansweredAwaitedReadKeepsItsBoundedRecord(t *testing.T) {
	t.Parallel()
	rig := newFrontierRig(t)
	awaited, full := rig.removedAwaitedBeforeAFullBatch(t)
	last := full[len(full)-1]
	before := rig.frontierRecord(t)

	relay := testnats.StartUnansweredRelayOn(t, rig.url, "$JS.API.STREAM.MSG.GET."+bus.Stream)
	b := rig.newHolder(t, "b", func(cfg *holderConfig) { cfg.getsURL = relay.URL() }, requestsWithin(time.Second))
	relay.Arm(1)
	b.start(t)

	if end := b.settled(t); end.End != censusEndLeft || end.LastSeq != last {
		t.Fatalf("the batch of the start whose read drew no answer settled as %+v, want %s through %d", end, censusEndLeft, last)
	}
	if sent := relay.Sent(); sent < 1 {
		t.Fatalf("UNKNOWN: the new holder sent %d stream gets, so none went unanswered", sent)
	}
	read := rig.frontierRecord(t)
	requireCensusRecord(t, "after the start that proved nothing", read, awaited[2], awaited, 0)
	if read.Revision != before.Revision {
		t.Fatalf("the record moved to revision %d at a start that proved nothing, want it at %d", read.Revision, before.Revision)
	}
	if got := b.observed(t); got != 0 {
		t.Fatalf("the new holder counted %d messages at a start that proved nothing, want none", got)
	}
	if info := rig.info(t); info.NumAckPending != len(full) {
		t.Fatalf("after the start that proved nothing the durable holds %d unacknowledged, want the batch's %d", info.NumAckPending, len(full))
	}

	b.acknowledged(t, last)
	requireCensusRecord(t, "once the reads answered again", rig.frontierRecord(t), last, nil, 3)
	if got := b.observed(t); got != len(full) {
		t.Fatalf("the new holder counted %d messages, want the batch's %d", got, len(full))
	}
}

// S23. The first count on a stream never written, whose first sequence reads 0, starts at F = 0
// with no underflow, and the first message stored later counts once. On a stream emptied after
// writes the first count starts at F = FirstSeq - 1: the removed prefix below that baseline is in
// no count, and a hole above it counts in U.
func TestTheFirstCensusOnAnEmptyStreamDoesNotUnderflow(t *testing.T) {
	t.Parallel()
	// baselined starts a listener and answers it held before its first fetch, with its baseline.
	baselined := func(t *testing.T, rig *frontierRig) (*censusHolder, *censusGate, censusstate.FrontierRead) {
		t.Helper()
		a := rig.newHolder(t, "a")
		fetch := a.hold(barrierCensusBeforeFetch)
		a.start(t)
		fetch.await(t)
		return a, fetch, rig.frontierRecord(t)
	}
	t.Run("a stream never written", func(t *testing.T) {
		t.Parallel()
		rig := newFrontierRig(t)
		a, fetch, baseline := baselined(t, rig)
		requireCensusRecord(t, "the baseline of a stream never written", baseline, 0, nil, 0)
		if baseline.Record.BaselineSequence != 0 {
			t.Fatalf("the baseline sequence of a stream never written is %d, want 0", baseline.Record.BaselineSequence)
		}
		fetch.open()
		message := rig.stored(t)
		a.acknowledged(t, message)
		if got := a.observed(t); got != 1 {
			t.Fatalf("the listener counted %d messages, want the first stored message once", got)
		}
		requireCensusRecord(t, "after the first message", rig.frontierRecord(t), message, nil, 0)
	})
	t.Run("a stream emptied after writes", func(t *testing.T) {
		t.Parallel()
		rig := newFrontierRig(t)
		written := rig.storedN(t, 3)
		rig.purged(t)
		a, fetch, baseline := baselined(t, rig)
		requireCensusRecord(t, "the baseline of an emptied stream", baseline, written[2], nil, 0)
		if baseline.Record.BaselineSequence != written[2]+1 {
			t.Fatalf("the baseline sequence of the emptied stream is %d, want its first sequence %d", baseline.Record.BaselineSequence, written[2]+1)
		}
		later := rig.storedN(t, 3)
		rig.deleted(t, later[1])
		fetch.open()
		a.acknowledged(t, later[2])
		if got := a.observed(t); got != 2 {
			t.Fatalf("the listener counted %d messages, want the 2 stored after the baseline", got)
		}
		requireCensusRecord(t, "after the first batch", rig.frontierRecord(t), later[2], nil, 1)
	})
}

// A census record names the stream it counts (envoy_stream_id), and a record that names another
// stream is no record of this one: its frontier and awaited sequences are places in a stream that
// is gone. A live census has a committed record when the notification stream is deleted and
// created again, under a new identity, and its census durable goes with it. Each message stored
// on the new stream then counts once, in the stored total and the recipients histogram, none reads
// as committed already, and the record that counts them names the new stream.
//
// Where no census durable is there, the listener writes a new baseline over the other stream's
// record, at its revision, and counts no reset. Where a durable is there, which another listener
// made on the new stream meanwhile, the listener starts a new count from that durable's
// acknowledgement floor at its pin gain and counts one reset. Either way it logs both identities,
// and never a recovered history.
func TestARecordOfAnotherStreamIsNoRecordOfThisOne(t *testing.T) {
	t.Parallel()
	// recreated is a live census with a record of five messages on the stream it names, whose
	// stream is then deleted and created again; before the stream goes, the holder is held before
	// its next fetch where pause asks it. It answers the holder, the gate where it is held, the
	// record on the old stream and both stream identities.
	recreated := func(t *testing.T, rig *frontierRig, pause bool) (*censusHolder, *censusGate, censusstate.FrontierRead, string, string) {
		t.Helper()
		a, _ := rig.holding(t, "a")
		fetch := a.pausedBeforeFetch(t)
		earlier := rig.storedN(t, 4)
		fetch.open()
		a.acknowledged(t, earlier[3])
		old, err := rig.consumers.StreamID(rig.ctx)
		if err != nil {
			t.Fatalf("read the stream's identity: %v", err)
		}
		before := rig.frontierRecord(t)
		if before.Record.Stream != old || before.Record.Frontier != earlier[3] {
			t.Fatalf("the record names the stream %q at frontier %d, want %q at %d", before.Record.Stream, before.Record.Frontier, old, earlier[3])
		}
		var gate *censusGate
		if pause {
			gate = a.pausedBeforeFetch(t)
		}
		if err := rig.js.DeleteStream(rig.ctx, bus.Stream); err != nil {
			t.Fatalf("delete the notification stream: %v", err)
		}
		owner, err := bus.ConnectOwningStream([]string{rig.url}, bus.WithReplicas(1), answeredRequests(t))
		if err != nil {
			t.Fatalf("create the notification stream again: %v", err)
		}
		t.Cleanup(owner.Close)
		renewed, err := rig.consumers.StreamID(rig.ctx)
		if err != nil || renewed == old {
			t.Fatalf("the stream created again has the identity %q (%v), want one other than %q", renewed, err, old)
		}
		return a, gate, before, old, renewed
	}
	// requireCountedOnTheNewStream fails unless a counted each of the three messages stored on the
	// new stream once, beside the five of the old one, and the record names the new stream.
	requireCountedOnTheNewStream := func(t *testing.T, rig *frontierRig, a *censusHolder, stored []uint64, renewed string) censusstate.FrontierRead {
		t.Helper()
		a.acknowledged(t, stored[2])
		if got := a.observed(t); got != 8 {
			t.Fatalf("the holder counted %d stored messages in all, want 8: the old stream's 5 and the new stream's 3, none of which reads as committed already", got)
		}
		recipients := fmt.Sprintf("%s_count{family=%q,kind=%q}", streamMessageRecipientsMetric, "team", censusKindSession)
		if got := censusSample(t, a.met, streamMessageRecipientsMetric, recipients); got != 8 {
			t.Fatalf("%s = %v, want 8", recipients, got)
		}
		read := rig.frontierRecord(t)
		requireCensusRecord(t, "after the new stream's messages were counted", read, stored[2], nil, 0)
		if read.Record.Stream != renewed {
			t.Fatalf("the record names the stream %q, want the new stream's %q", read.Record.Stream, renewed)
		}
		rig.awaitAcknowledged(t, stored[2])
		return read
	}
	// requireBothIdentitiesLogged fails unless a logged that the record named the old stream and
	// the stream is the new one, and claims no recovered history.
	requireBothIdentitiesLogged := func(t *testing.T, a *censusHolder, old, renewed string) {
		t.Helper()
		if lines := a.logs.Lines("names another stream"); !strings.Contains(lines, old) || !strings.Contains(lines, renewed) {
			t.Fatalf("the holder logged no line naming the record's stream %q and the stream %q:\n%s", old, renewed, a.logs.String())
		}
		if logs := a.logs.String(); strings.Contains(logs, "recovered") {
			t.Fatalf("the holder claims a recovered history:\n%s", logs)
		}
	}

	t.Run("no census durable: a new baseline", func(t *testing.T) {
		t.Parallel()
		rig := newFrontierRig(t)
		a, _, before, old, renewed := recreated(t, rig, false)
		stored := rig.storedN(t, 3)
		read := requireCountedOnTheNewStream(t, rig, a, stored, renewed)
		if read.Record.BaselineSequence > stored[0] || !read.Record.BaselineWrittenAt.After(before.Record.BaselineWrittenAt) {
			t.Fatalf("the record's baseline is %d written at %s, want a new baseline on the new stream at or below %d, written after %s",
				read.Record.BaselineSequence, read.Record.BaselineWrittenAt, stored[0], before.Record.BaselineWrittenAt)
		}
		if resets := a.resets(t); resets != 0 {
			t.Fatalf("the holder counted %v resets, want none for a new baseline", resets)
		}
		requireBothIdentitiesLogged(t, a, old, renewed)
	})

	t.Run("a census durable another listener made: a new count", func(t *testing.T) {
		t.Parallel()
		rig := newFrontierRig(t)
		a, held, _, old, renewed := recreated(t, rig, true)
		if err := rig.consumers.MakeCensusConsumer(rig.ctx, frontierTTL); err != nil {
			t.Fatalf("make the census durable on the new stream: %v", err)
		}
		stored := rig.storedN(t, 3)
		held.open()
		read := requireCountedOnTheNewStream(t, rig, a, stored, renewed)
		if read.Record.BaselineSequence != 0 {
			t.Fatalf("the new count's baseline sequence is %d, want the new durable's acknowledgement floor 0", read.Record.BaselineSequence)
		}
		if resets := a.resets(t); resets != 1 {
			t.Fatalf("the holder counted %v resets, want 1 for the new count", resets)
		}
		requireBothIdentitiesLogged(t, a, old, renewed)
	})

	t.Run("a sequence the old stream left observed counts on the new stream", func(t *testing.T) {
		t.Parallel()
		rig := newFrontierRig(t)
		relay := testnats.StartUnansweredRelayOn(t, rig.url, kvFrontierSubject)
		a, first := rig.holding(t, "a", storeThrough(relay.URL()), requestsWithin(time.Second))
		fetch := a.pausedBeforeFetch(t)
		left := rig.stored(t)
		counted := a.hold(barrierCensusBeforeCommit)
		fetch.open()
		counted.await(t)
		relay.Arm(censusCommitRounds)
		parked := a.hold(barrierCensusBeforeFetch)
		counted.open()
		if end := a.settled(t); end.End != censusEndLeft || end.LastSeq != left {
			t.Fatalf("the old stream's batch whose commit could not be made settled as %+v, want %s at %d", end, censusEndLeft, left)
		}
		parked.await(t)
		if got := a.observed(t); got != 2 {
			t.Fatalf("the holder counted %d messages on the old stream, want 2: sequences %d and %d", got, first, left)
		}
		old, err := rig.consumers.StreamID(rig.ctx)
		if err != nil {
			t.Fatalf("read the stream's identity: %v", err)
		}

		if err := rig.js.DeleteStream(rig.ctx, bus.Stream); err != nil {
			t.Fatalf("delete the notification stream: %v", err)
		}
		owner, err := bus.ConnectOwningStream([]string{rig.url}, bus.WithReplicas(1), answeredRequests(t))
		if err != nil {
			t.Fatalf("create the notification stream again: %v", err)
		}
		t.Cleanup(owner.Close)
		renewed, err := rig.consumers.StreamID(rig.ctx)
		if err != nil || renewed == old {
			t.Fatalf("the stream created again has the identity %q (%v), want one other than %q", renewed, err, old)
		}
		stored := rig.storedN(t, int(left))
		if stored[len(stored)-1] != left {
			t.Fatalf("UNKNOWN: the new stream stored its messages at %v, not up to the old stream's sequence %d", stored, left)
		}
		parked.open()

		a.acknowledged(t, left)
		if got := a.observed(t); got != 2+len(stored) {
			t.Fatalf("the holder counted %d messages in all, want %d: the old stream's 2 and each of the new stream's %d once, its message at %d among them", got, 2+len(stored), len(stored), left)
		}
		read := rig.frontierRecord(t)
		requireCensusRecord(t, "after the new stream's messages were counted", read, left, nil, 0)
		if read.Record.Stream != renewed {
			t.Fatalf("the record names the stream %q, want the new stream's %q", read.Record.Stream, renewed)
		}
	})
}

// A stream that carries no identity (bus.StreamIDMetadataKey) proves nothing about whether the
// census record is its own: at such a read the census writes no new baseline and commits nothing,
// and it counts and acknowledges nothing; it logs this once. The stream's keeper puts a missing
// identity back, which the rows do themselves with their keepers held off, and a read after that
// decides: the census then counts each stored message once.
func TestAStreamThatCarriesNoIdentityProvesNothing(t *testing.T) {
	t.Parallel()
	// identityRemoved takes the identity off the stream's metadata, and answers what puts it back.
	identityRemoved := func(t *testing.T, rig *frontierRig) func() {
		t.Helper()
		info, err := rig.stream.Info(rig.ctx)
		if err != nil {
			t.Fatalf("read the stream: %v", err)
		}
		id := info.Config.Metadata[bus.StreamIDMetadataKey]
		if id == "" {
			t.Fatalf("UNKNOWN: the stream carries no %s to take off", bus.StreamIDMetadataKey)
		}
		bare := info.Config
		bare.Metadata = maps.Clone(info.Config.Metadata)
		delete(bare.Metadata, bus.StreamIDMetadataKey)
		if _, err := rig.js.UpdateStream(rig.ctx, bare); err != nil {
			t.Fatalf("take the stream's identity off: %v", err)
		}
		if _, err := rig.consumers.StreamID(rig.ctx); !errors.Is(err, bus.ErrNoStreamID) {
			t.Fatalf("the stream's identity reads %v once taken off, want bus.ErrNoStreamID", err)
		}
		return func() {
			t.Helper()
			restored := bare
			restored.Metadata = maps.Clone(bare.Metadata)
			restored.Metadata[bus.StreamIDMetadataKey] = id
			if _, err := rig.js.UpdateStream(rig.ctx, restored); err != nil {
				t.Fatalf("put the stream's identity back: %v", err)
			}
		}
	}
	// requireLoggedOnce fails unless a logged the stream's missing identity in one line.
	requireLoggedOnce := func(t *testing.T, a *censusHolder) {
		t.Helper()
		if lines := strings.Count(a.logs.Lines("the stream carries no identity"), "\n"); lines != 1 {
			t.Fatalf("the holder logged the stream's missing identity in %d lines, want 1:\n%s", lines, a.logs.String())
		}
	}

	t.Run("at a pin gain over a record", func(t *testing.T) {
		t.Parallel()
		rig := frontierRigOver(t, newKnownSessionRig(t, bus.WithKeepInterval(time.Hour)))
		a, first := rig.holding(t, "a")
		fetch := a.pausedBeforeFetch(t)
		restore := identityRemoved(t, rig)
		before := rig.frontierRecord(t)
		rig.unpinned(t)
		message := rig.stored(t)
		fetch.open()

		for range 2 {
			if end := a.settled(t); end.End != censusEndLeft || end.LastSeq != message {
				t.Fatalf("the batch of a pin gain on a stream with no identity settled as %+v, want %s at %d", end, censusEndLeft, message)
			}
		}
		if read := rig.frontierRecord(t); read.Revision != before.Revision {
			t.Fatalf("the record moved to revision %d on a stream with no identity, want it at %d", read.Revision, before.Revision)
		}
		if got := a.observed(t); got != 1 {
			t.Fatalf("the holder counted %d messages on a stream with no identity, want only the 1 before it (sequence %d)", got, first)
		}
		if info := rig.info(t); info.NumAckPending != 1 || info.AckFloor != first {
			t.Fatalf("the durable holds %d unacknowledged above floor %d on a stream with no identity, want the message %d unacknowledged above %d", info.NumAckPending, info.AckFloor, message, first)
		}
		requireLoggedOnce(t, a)

		restore()
		a.acknowledged(t, message)
		if got := a.observed(t); got != 2 {
			t.Fatalf("the holder counted %d messages once the identity was back, want 2", got)
		}
		requireCensusRecord(t, "once the identity was back", rig.frontierRecord(t), message, nil, 0)
	})

	t.Run("at the start, with no record", func(t *testing.T) {
		t.Parallel()
		rig := frontierRigOver(t, newKnownSessionRig(t, bus.WithKeepInterval(time.Hour)))
		restore := identityRemoved(t, rig)
		message := rig.stored(t)
		a := rig.startHolder(t, "a")
		testwait.Until(t, "the holder to log the stream's missing identity", func() (string, bool) {
			lines := a.logs.Lines("the stream carries no identity")
			return lines, lines != ""
		})
		// Its open is tried again meanwhile, every retryWait, and each read finds no identity.
		testwait.Span(t, 10*a.engine.cfg.retryWait, "no event reports an open that read no identity: the test's state shows nothing of the retried reads, and no later action of the test reaches them")
		if read, err := rig.admin.ReadFrontier(rig.ctx); err != nil || read.Record != nil {
			t.Fatalf("the census record reads %+v, %v on a stream with no identity, want none: no new baseline", read, err)
		}
		if _, err := rig.consumers.CensusInfo(rig.ctx); !errors.Is(err, bus.ErrCensusConsumerNotFound) {
			t.Fatalf("the census durable reads %v on a stream with no identity, want none", err)
		}
		requireLoggedOnce(t, a)

		restore()
		a.acknowledged(t, message)
		if got := a.observed(t); got != 1 {
			t.Fatalf("the holder counted %d messages once the identity was back, want 1", got)
		}
		requireCensusRecord(t, "once the identity was back", rig.frontierRecord(t), message, nil, 0)
	})
}

// censusListenerBinary is the listener's observation build whose census durable has frontierTTL
// as its PinnedTTL (-X main.censusPinnedTTLBuild), built once for every test of the process that
// starts a census listener.
func censusListenerBinary(t *testing.T) string {
	t.Helper()
	return listenertest.Binary(t, listenertest.Build{Tags: []string{listenertest.ObservationTag}, X: []string{"main.censusPinnedTTLBuild=" + frontierTTL.String()}})
}

// censusListener is a listener process of censusListenerBinary.
type censusListener struct {
	*listenertest.Listener
	machineID string
}

// startCensusListener starts a listener process of the census build as machineID against the NATS
// at uri, with its observation control server and env added to its environment, and waits until
// it holds its binding and its census has read the stream's consumer list once, from when it can
// count.
func startCensusListener(t *testing.T, uri, machineID string, env ...string) *censusListener {
	t.Helper()
	return startCensusListenerAs(t, listenertest.Options{NATSURL: uri, MachineID: machineID, Env: env})
}

// startCensusListenerAs is startCensusListener as options say, with the census build, the shared
// /v1 bearer and the observation control server set over them: a row whose listener's grant
// cannot provision the server provisions it as its admin and sets Unprovisioned.
func startCensusListenerAs(t *testing.T, options listenertest.Options) *censusListener {
	t.Helper()
	options.Binary, options.Token, options.Observe = censusListenerBinary(t), listenerTestToken, true
	started := listenertest.Start(t, options)
	machineID := options.MachineID
	listener := &censusListener{Listener: started, machineID: machineID}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("listener %s:\n%s", machineID, started.Output.String())
		}
	})
	started.WaitForOutput(t, readyLine)
	testwait.Until(t, "the census of "+machineID+" to read the stream's consumer list", func() (string, bool) {
		reads, ok := listener.Sample(t, streamCensusListReadsMetric)
		return fmt.Sprintf("%v (served: %t)", reads, ok), ok && reads >= 1
	})
	return listener
}

// counted is how many stored messages of the family team the listener's census has counted
// (envoy_stream_messages_stored_total): the rows store their messages on team subjects, and a
// listener process stores messages of its own on others, its ready report among them, which the
// census counts in their own families.
func (l *censusListener) counted(t *testing.T) int {
	t.Helper()
	return l.Stored(t, "team")
}

// awaitCounted waits until the listener's census has counted want stored messages of the family
// team.
func (l *censusListener) awaitCounted(t *testing.T, want int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the census of %s to have counted %d stored team messages", l.machineID, want), func() (int, bool) {
		counted := l.counted(t)
		return counted, counted == want
	})
}

// cleanStopLostSends is how many sends of the held batch's commit the relay of
// TestACleanStopCommitsItsBatch drops. The census waits its whole request wait for each
// (storeRequestWaitOr(bus.RequestTimeout), as the census build sets no storeRequestWaitBuild)
// before it reads the record back and sends the commit again, so the commit lands no sooner than
// two request waits after the stop releases the hold: past the HTTP stop's budget (stopHTTPGrace,
// as the census build sets no stopHTTPGraceBuild), however soon the stop reaches the census's
// drain.
const cleanStopLostSends = 2

// S13. A holder stopped with SIGTERM while it holds a batch it counted commits that batch,
// acknowledges it and exits, and the listener that takes the count next counts nothing of it,
// though the commit lands only past what is left of the HTTP stop's budget: the stop's wait for the
// census's record is not bounded by that budget. The row holds the listener process at
// census-before-commit, where the batch is counted and neither recorded nor acknowledged, has the
// relay the listener connects through drop the next cleanStopLostSends sends of the record's
// commit, and stops the listener there: the stop releases the hold.
func TestACleanStopCommitsItsBatch(t *testing.T) {
	t.Parallel()
	if held := cleanStopLostSends * bus.RequestTimeout; held <= stopHTTPGrace {
		t.Fatalf("the relay holds the commit for %s of request waits, within the HTTP stop's budget of %s: the row's premise is a commit that lands past it", held, stopHTTPGrace)
	}
	uri := testnats.URL(t)
	relay := testnats.StartUnansweredRelayOn(t, uri, kvFrontierSubject)
	a := startCensusListener(t, relay.URL(), "census-clean-stop-a")
	wire := newCensusWire(t, uri, nil)
	wire.caughtUp(t)
	hold := a.Control.Arm(t, listenertest.BarrierCensusBeforeCommit, listenertest.Selector{})
	seq := a.Control.Seq(t)
	message := wire.stored(t)
	reached := a.Control.AwaitReached(t, seq, hold)
	if reached.Census == nil || reached.Census.FirstSeq != message || reached.Census.LastSeq != message {
		t.Fatalf("census-before-commit held %+v, want the batch of the message %d", reached.Census, message)
	}
	a.awaitCounted(t, 1)
	before := wire.frontierRecord(t)
	if before.Record.Frontier >= message || before.Record.Nonce != reached.Census.Nonce {
		t.Fatalf("the record is at frontier %d with nonce %s while the batch of %d is held before its commit, which reports the nonce %s", before.Record.Frontier, before.Record.Nonce, message, reached.Census.Nonce)
	}
	if info := wire.info(t); info.NumAckPending != 1 {
		t.Fatalf("the durable holds %d unacknowledged while the batch is held before its commit, want 1", info.NumAckPending)
	}

	relay.Arm(cleanStopLostSends)
	a.Signal(t, syscall.SIGTERM)
	testwait.Receive(t, "the stopped listener to exit", a.Exited)
	requireCensusRecord(t, "after the clean stop", wire.frontierRecord(t), message, nil, 0)
	wire.awaitAcknowledged(t, message)
	if sent := relay.Sent(); sent != cleanStopLostSends+1 {
		t.Fatalf("the stopping listener sent the batch's commit %d times, want the %d the relay dropped and the one that landed", sent, cleanStopLostSends)
	}
	if lines := a.Output.Lines("the census still holds a batch it counted at shutdown"); lines != "" {
		t.Fatalf("the stopped listener did not finish its batch within its stop: %s", lines)
	}

	b := startCensusListener(t, uri, "census-clean-stop-b")
	wire.stored(t)
	b.awaitCounted(t, 1)
	last := wire.caughtUp(t)
	requireCensusRecord(t, "after the next holder's count", wire.frontierRecord(t), last, nil, 0)
	if got := b.counted(t); got != 1 {
		t.Fatalf("the next holder counted %d team messages, want only the 1 stored after the stop", got)
	}
}

// The census reads the stream's consumer list every five minutes where
// ENVOY_STREAM_CENSUS_LIST_INTERVAL is unset. The row starts the observation build with no
// override and moves only the controlled clock the census's list schedule runs on: the schedule
// arms its next read five minutes after the last; at 299 s the census reads nothing, though it
// passes census-before-fetch twice after the move, and at 300 s it reads the list once. Its
// fetches, its pin and NATS keep the real clock.
func TestTheCensusDefaultListCadenceIsFiveMinutes(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	listener := startCensusListener(t, uri, "census-cadence")
	newCensusWire(t, uri, nil).caughtUp(t)
	control := listener.Control
	var reads float64
	testwait.Until(t, "the census's next consumer-list read to be armed five minutes past the controlled clock's present", func() (listenertest.Clock, bool) {
		clock := control.Clock(t)
		reads, _ = listener.Sample(t, streamCensusListReadsMetric)
		return clock, slices.ContainsFunc(clock.Armed, clock.Now.Add(5*time.Minute).Equal)
	})

	control.Advance(t, 299*time.Second)
	after := control.Seq(t)
	for range 2 {
		after = control.Await(t, after, "the census to pass census-before-fetch after the clock moved", func(event listenertest.Event) bool {
			return event.Kind == listenertest.EventPassed && event.Barrier == listenertest.BarrierCensusBeforeFetch
		}).Seq
	}
	if got, _ := listener.Sample(t, streamCensusListReadsMetric); got != reads {
		t.Fatalf("the census made %v consumer-list reads at 299 s, want the %v it had made before", got, reads)
	}

	control.Advance(t, time.Second)
	testwait.Until(t, "the census to read the consumer list once at 300 s", func() (float64, bool) {
		got, _ := listener.Sample(t, streamCensusListReadsMetric)
		return got, got == reads+1
	})
}
