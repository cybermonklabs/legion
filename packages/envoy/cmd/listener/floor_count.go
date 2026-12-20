package main

// The floor counting of the service durables whose programs serve no metrics of their own: the
// daemon's, OSS Verify's and each durable outside the list in code (docs/architecture.md, "Service
// durables", "The census bucket"). Only the census holder counts, at each of its reads of the
// stream's consumer list, in the census's batch loop and between two batches: it reads each such
// durable's acknowledgement floor, counts the stored messages matching the durable's filter that
// each advance passed, and commits that count, the durables' generations and frontiers and the
// cumulative totals together in the floor checkpoint (censusstate.FloorKey). Every listener that
// runs the census serves the totals of the newest committed checkpoint it holds. It only
// measures: it reads the stream and the consumer list and writes the checkpoint, and nothing here
// delivers, acknowledges or changes a consumer.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/censusstate"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/servicedurables"
)

// floorPendingBound is the most the census holder keeps for the floor counting, across every
// floor-counted durable: each pending sequence and each span of counted sequences (floorDurable)
// takes one, at 8 and 16 bytes, so at most 16 MB.
const floorPendingBound = 1_000_000

// floorResolveRounds bounds the reads back of a commit of the checkpoint whose answer was lost and
// whose first read back did not answer either.
const floorResolveRounds = 3

// floorReadBound is the most stream sequences one read of the stream for the floor counting spans,
// headers only: the read runs from the lowest sequence a durable needs read, and stops where it
// reaches this many past it, short of the stream's last sequence where the stream holds more. That
// sequence is then the read frontier, and the next read of the consumer list goes on from it, so
// the first read over a long retained stream classifies it over several reads, each sequence once,
// and drops none.
const floorReadBound = 100_000

// floorReadWait bounds one read of the stream for the floor counting: a read that has not ended by
// then commits nothing, and the next read of the consumer list reads again.
const floorReadWait = time.Minute

// floorPendingBoundBuild is a test build's lower pending bound, a count from 1 to
// floorPendingBound, which a test that runs the listener's binary sets with
// -ldflags "-X main.floorPendingBoundBuild=<n>". It is empty in every other build, which keeps
// floorPendingBound.
var floorPendingBoundBuild string

// listenerFloorPendingBound is the pending bound this binary's floor counting runs with
// (floorPendingBoundOf).
var listenerFloorPendingBound = floorPendingBoundOf(floorPendingBoundBuild)

// floorPendingBoundOf is the pending bound value names, floorPendingBound where it is empty. A
// value that is no count from 1 to floorPendingBound stops the build's start.
func floorPendingBoundOf(value string) int {
	if value == "" {
		return floorPendingBound
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < 1 || n > floorPendingBound {
		panic("main.floorPendingBoundBuild is " + strconv.Quote(value) + ", which is no count from 1 to " + strconv.Itoa(floorPendingBound))
	}
	return n
}

// The floor counting's series (docs/architecture.md, "Delivery and traffic series").
const (
	floorPassedMetric    = "envoy_service_durable_floor_passed_messages_total"
	floorUncountedMetric = "envoy_service_durable_uncounted_total"
	floorEpochMetric     = "envoy_service_durable_floor_epoch_start_seconds"
	floorPendingMetric   = "envoy_service_durable_pending_sequences"
	floorPositionMetric  = "envoy_service_durable_ack_floor"
)

// The reasons a message the floor counting could not count is uncounted for, the values of
// envoy_service_durable_uncounted_total's reason label beside metrics.Other.
const (
	// floorUncountedUnread: a sequence known to match that the stream removed before a floor
	// passed it, or, as an upper bound, a hole whose match the holder cannot know: one whose
	// subject it never read, or one only a recreated durable's old filters were matched against.
	floorUncountedUnread = "unread"
	// floorUncountedBound: a pending sequence the bound closed into a span of counted sequences, or
	// a sequence between the entries it closed, matching or not (floorCounter.bound).
	floorUncountedBound = "bound"
	// floorUncountedRecreated: a matching message between the old generation's frontier and the
	// first floor of the durable made again.
	floorUncountedRecreated = "recreated"
)

// floorUncountedReasons is every reason, in the order the docs list them.
var floorUncountedReasons = []string{floorUncountedUnread, floorUncountedBound, floorUncountedRecreated}

// acknowledgementCountedValues are the `durable` values whose acknowledgements their own programs
// count where they send them (bus.DurableAcks): Dispatch's three durables and the listeners'
// machine durables. Every other value is floor-counted.
var acknowledgementCountedValues = []string{
	servicedurables.Label(bus.DispatchDeliveryDurable),
	servicedurables.Label(bus.DispatchJobDurable),
	servicedurables.Label(bus.DispatchLegionStateDurable),
	servicedurables.Label(bus.ListenerDurable("machine")),
}

// floorCountedValue reports whether the census holder counts the floors of the durables of value.
func floorCountedValue(value string) bool {
	return !slices.Contains(acknowledgementCountedValues, value)
}

// floorCountedValues is every floor-counted value, in servicedurables.Values' order, other last.
func floorCountedValues() []string {
	return slices.DeleteFunc(servicedurables.Values(), func(value string) bool { return !floorCountedValue(value) })
}

// floorSeries is the floor counting's series on one listener: the committed totals and their
// epoch's start, which the listener serves from the newest committed checkpoint its census store
// holds, the position samples and the pending count, which only the census holder serves.
type floorSeries struct {
	store                              *censusstate.Store
	passed, uncounted, epoch, position *metrics.SnapshotFamily
	pending                            *metrics.FixedGauge
	// withheld, while set, is what the listener serves in place of the store's newest committed
	// checkpoint: the census holder sets it before a commit and clears it once it publishes the
	// commit, so a commit made and not yet published changes no sample.
	withheld atomic.Pointer[floorServed]
	// decoded is the totals of the checkpoint the last scrape decoded, by its incarnation and
	// revision, so a scrape decodes a checkpoint once.
	decoded atomic.Pointer[floorDecoded]
	// positions is each floor-counted and acknowledgement-counted value's position, nil on a
	// listener that does not hold the count.
	positions atomic.Pointer[map[string]uint64]
}

// floorServed is the totals a listener serves while the holder withholds a commit: nil for none.
type floorServed struct{ totals *floorTotals }

// floorDecoded is the totals of the checkpoint stored at revision of the bucket incarnation epoch.
type floorDecoded struct {
	epoch, revision uint64
	totals          *floorTotals
}

// floorTotals are the cumulative totals of one committed checkpoint and the start of the epoch
// they count from, read and never changed.
type floorTotals struct {
	passed     map[string]uint64
	uncounted  map[string]map[string]uint64
	epochStart time.Time
}

// registerFloorSeries registers on met the floor counting's series of docs/architecture.md's
// "Delivery and traffic series" over store, the census store whose checkpoint they serve: the two
// committed totals and their epoch's start from one snapshot each scrape
// (metrics.NewSnapshotCollector), so a scrape never pairs totals with another epoch's start, the
// position from the holder's last list read, and the pending count. A scrape sends no request, and
// a listener that holds no checkpoint it reads, or no count, writes those series' HELP and TYPE
// lines and no sample.
func registerFloorSeries(met *metrics.Registry, store *censusstate.Store) *floorSeries {
	durable := metrics.Label{Name: "durable", Values: servicedurables.Values()}
	s := &floorSeries{
		store: store,
		passed: metrics.NewSnapshotCounter(floorPassedMetric,
			"The committed total of stored messages matching a service durable's filter that the advances of its acknowledgement floor passed, by the durable's value; a reading takes the listeners that serve the newest envoy_service_durable_floor_epoch_start_seconds and the largest value among them, never the sum", durable),
		uncounted: metrics.NewSnapshotCounter(floorUncountedMetric,
			"The committed total of messages the floor counting could not count, by the durable's value and the reason; a reading takes the listeners that serve the newest envoy_service_durable_floor_epoch_start_seconds and the largest value among them, never the sum",
			durable, metrics.Label{Name: "reason", Values: floorUncountedReasons}),
		epoch: metrics.NewSnapshotGauge(floorEpochMetric,
			"The UTC wall-clock time at which the committed floor checkpoint's epoch started, served with its totals from one snapshot; a new epoch's totals start again at 0, and what came before it is unknown"),
		position: metrics.NewSnapshotGauge(floorPositionMetric,
			"The lowest acknowledgement floor (AckFloor.Stream) among the service durables of a value, from the census holder's last read of the consumer list", durable),
		pending: met.NewFixedGauge(floorPendingMetric,
			"The matching sequences the census holder keeps pending for the floor counting"),
	}
	met.NewSnapshotCollector(func(samples *metrics.SnapshotSamples) {
		totals := s.totals()
		if totals == nil {
			return
		}
		for _, value := range floorCountedValues() {
			samples.Uint(s.passed, totals.passed[value], value)
			for _, reason := range floorUncountedReasons {
				samples.Uint(s.uncounted, totals.uncounted[value][reason], value, reason)
			}
		}
		samples.Float(s.epoch, float64(totals.epochStart.UnixNano())/1e9)
	}, s.passed, s.uncounted, s.epoch)
	met.NewSnapshotCollector(func(samples *metrics.SnapshotSamples) {
		positions := s.positions.Load()
		if positions == nil {
			return
		}
		for value, floor := range *positions {
			samples.Uint(s.position, floor, value)
		}
	}, s.position)
	return s
}

// totals is the totals the listener serves now: the withheld ones while the holder withholds a
// commit, else those of the newest committed checkpoint its store serves; nil where it serves no
// checkpoint, or one whose state this build does not read.
func (s *floorSeries) totals() *floorTotals {
	if held := s.withheld.Load(); held != nil {
		return held.totals
	}
	snapshot, ok := s.store.Snapshot()
	if !ok || snapshot.Floor == nil {
		return nil
	}
	if cached := s.decoded.Load(); cached != nil && cached.epoch == snapshot.Epoch && cached.revision == snapshot.Floor.Revision {
		return cached.totals
	}
	totals, err := decodeFloorTotals(snapshot.Floor.Floor.State)
	if err != nil {
		return nil
	}
	s.decoded.Store(&floorDecoded{epoch: snapshot.Epoch, revision: snapshot.Floor.Revision, totals: totals})
	return totals
}

// decodeFloorTotals reads the totals and the epoch start alone of a checkpoint's state, of a format
// this build reads (decodeFloorState).
func decodeFloorTotals(raw json.RawMessage) (*floorTotals, error) {
	var state struct {
		Version        int                          `json:"version"`
		EpochStartedAt time.Time                    `json:"epoch_started_at"`
		FloorPassed    map[string]uint64            `json:"floor_passed"`
		Uncounted      map[string]map[string]uint64 `json:"uncounted"`
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		return nil, err
	}
	if state.Version != floorStateVersion {
		return nil, errFloorStateUnsupported
	}
	if state.EpochStartedAt.IsZero() {
		return nil, errFloorStateMalformed
	}
	return &floorTotals{passed: state.FloorPassed, uncounted: state.Uncounted, epochStart: state.EpochStartedAt}, nil
}

// withhold has the listener serve the totals it serves now until publish or unwithhold.
func (s *floorSeries) withhold() {
	if s == nil {
		return
	}
	s.withheld.Store(&floorServed{totals: s.totals()})
}

// unwithhold ends a withhold that published nothing: the listener serves its store's newest
// committed checkpoint again.
func (s *floorSeries) unwithhold() {
	if s == nil {
		return
	}
	s.withheld.Store(nil)
}

// publish ends a withhold once the holder's commit landed, so the listener serves the committed
// checkpoint its store now holds, and sets the pending count that checkpoint holds.
func (s *floorSeries) publish(pending int) {
	if s == nil {
		return
	}
	s.withheld.Store(nil)
	s.pending.Set(float64(pending))
}

// setPositions sets the position samples, nil for none.
func (s *floorSeries) setPositions(positions map[string]uint64) {
	if s == nil {
		return
	}
	if positions == nil {
		s.positions.Store(nil)
		return
	}
	s.positions.Store(&positions)
}

// release is a listener that no longer holds the count: it serves no position and nothing
// pending.
func (s *floorSeries) release() {
	if s == nil {
		return
	}
	s.positions.Store(nil)
	s.pending.Set(0)
}

// floorConfig is what a floor counter is built over.
type floorConfig struct {
	// store is the census store the counter reads and commits the checkpoint through.
	store *censusstate.Store
	// consumers proves a durable's deletion (ConsumerGone) and reads the stream's stored
	// subjects (StoredSubjects); client reads the stream's identity and last sequence.
	consumers *bus.SessionConsumers
	client    *bus.Client
	logger    *logging.Logger
	// bound is the most sequences the counter keeps pending (listenerFloorPendingBound), and
	// readBound the most stream sequences one read of the stream spans (floorReadBound).
	bound, readBound int
	// requestWait bounds each request the counter makes but the read of the stream's subjects,
	// which floorReadWait bounds.
	requestWait time.Duration
}

// floorCounter is the census holder's floor counting (tick). The census's batch loop runs it at
// each read of the consumer list, so one goroutine reads and writes every field: one goroutine
// owns each checkpoint proposal.
type floorCounter struct {
	cfg floorConfig
	// series is the listener's floor series, which the census store registers before the census
	// runs; nil writes no sample.
	series *floorSeries
	// observe is where the counter reports each of its commit's boundaries: the observation
	// build's barriers (observeFloor), which every other build passes at once.
	observe func(ctx context.Context, boundary string, floor observedFloor)

	// pin is the census pin id under which the counter claimed the checkpoint, with owner its
	// owner token for that hold, and claimed says a commit of the checkpoint under owner landed.
	// stopped is a pin id under which a commit was refused over another owner's checkpoint: the
	// counter counts no floor until it holds the count under another pin id.
	pin, owner, stopped string
	claimed             bool
	// at is the checkpoint the counter last read or committed, which its next commit is fenced on;
	// state is the floor counting's state it counts from, of the stream stream: at's, or a new
	// epoch's where at holds no checkpoint of that stream. fresh says state is a new epoch's that
	// no commit of the counter's has written yet, whose landing logs it (landed).
	at     censusstate.FloorRead
	state  *floorState
	stream string
	fresh  bool
	// outstanding is the nonce of each commit whose answer was lost and that can still land: a
	// later read of the checkpoint carrying one of them is that commit, landed.
	outstanding map[string]bool
	// positions is the acknowledgement floor of each service durable by its logical name
	// (bus.ServiceDurableOf), with the consumer it was read from, as the last list read that gave
	// the durable an incarnation gave it (listedDurablesOf).
	positions map[string]durablePosition
	// warned is each step whose failure the counter has logged since it last committed.
	warned map[string]bool
}

// newFloorCounter is a floor counter over cfg that holds nothing.
func newFloorCounter(cfg floorConfig) *floorCounter {
	return &floorCounter{cfg: cfg, observe: observeFloor, outstanding: map[string]bool{}, positions: map[string]durablePosition{}, warned: map[string]bool{}}
}

// durablePosition is a service durable's acknowledgement floor and the consumer, its incarnation,
// it was read from.
type durablePosition struct {
	incarnation string
	floor       uint64
}

// warn logs, once until the counter next commits, that step failed with err; the counter tries
// again at its next tick.
func (f *floorCounter) warn(step string, err error) {
	if f.warned[step] {
		return
	}
	f.warned[step] = true
	f.cfg.logger.Warn("the floor counting could not "+step+"; it tries again at the next read of the consumer list", slog.String("error", err.Error()))
}

// within is ctx bounded by the counter's request wait.
func (f *floorCounter) within(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, f.cfg.requestWait)
}

// censusPinnedTo reports whether list's entry of the census durable names pin as the pinned client
// of its group: the listener whose census messages carry pin holds the count. A list that names the
// census missing gives no entry, and so names no holder.
func censusPinnedTo(list bus.ConsumerList, pin string) bool {
	if pin == "" {
		return false
	}
	for _, info := range list.Consumers {
		if info.Name != bus.CensusDurable {
			continue
		}
		for _, group := range info.PriorityGroups {
			if group.Group == bus.CensusPriorityGroup {
				return group.PinnedClientID == pin
			}
		}
	}
	return false
}

// tick is the floor counting at one read of the consumer list, list, by a listener whose census
// messages carry pin, empty while it holds none. A listener that the list does not name as the
// census's pinned client counts nothing and serves no position.
func (f *floorCounter) tick(ctx context.Context, pin string, list bus.ConsumerList) {
	if !censusPinnedTo(list, pin) {
		f.release()
		return
	}
	f.count(ctx, pin, list)
}

// release forgets the hold: the next hold claims the checkpoint anew, with a new owner token. It
// runs at a read of the consumer list that does not name this listener the census's pinned client
// (tick), and at once each time the census engine stops holding the count (censusFrontier.atLoss),
// so a listener that lost the pin serves no position before its next read of the list. The
// committed checkpoint, and the totals the listener serves from it, stay as they are.
func (f *floorCounter) release() {
	f.series.release()
	f.pin, f.owner, f.stopped, f.claimed, f.state, f.stream = "", "", "", false, nil, ""
	f.at = censusstate.FloorRead{}
	clear(f.outstanding)
	clear(f.positions)
}

// count is the holder's floor counting at list, under pin: the position samples from the list;
// then, under a pin id whose checkpoint no other owner took, a claim of the checkpoint where the
// counter holds none under pin, the proposal of the durables' floors since the checkpoint, and one
// commit of it, published once it lands (commit).
func (f *floorCounter) count(ctx context.Context, pin string, list bus.ConsumerList) {
	missing := map[string]bool{}
	for _, name := range list.Missing {
		missing[name] = true
	}
	for name := range list.Offline {
		missing[name] = true
	}
	listed := map[string]*jetstream.ConsumerInfo{}
	for _, info := range list.Consumers {
		if bus.IsServiceDurable(info) {
			listed[info.Name] = info
		}
	}
	gone := map[string]bool{}
	isGone := func(name string) bool {
		if listed[name] != nil || missing[name] {
			return false
		}
		if known, ok := gone[name]; ok {
			return known
		}
		goneCtx, cancel := f.within(ctx)
		answer, err := f.cfg.consumers.ConsumerGone(goneCtx, name)
		cancel()
		gone[name] = err == nil && answer
		return gone[name]
	}
	f.readPositions(list, isGone)

	if pin == f.stopped {
		return
	}
	streamCtx, cancel := f.within(ctx)
	stream, last, err := f.cfg.client.StreamIDAndLastSequence(streamCtx)
	cancel()
	if err != nil {
		f.warn("read the stream's identity and last sequence", err)
		return
	}
	if pin != f.pin || f.state == nil {
		if !f.claim(ctx, pin) {
			return
		}
	} else if len(f.outstanding) > 0 && !f.settle(ctx) {
		return
	}
	if f.stream != stream {
		f.state, f.stream, f.fresh = newFloorState(), stream, true
	}
	next, err := f.propose(ctx, listed, missing, isGone, last)
	if err != nil {
		f.warn("read the stream's stored subjects", err)
		return
	}
	if len(next.Durables) == 0 && f.at.Record == nil {
		return
	}
	if f.claimed && f.at.Record != nil && f.at.Record.Stream == stream && sameFloorState(next, f.state) {
		return
	}
	f.commit(ctx, next)
}

// readPositions takes the acknowledgement floor of each service durable list gives an incarnation
// into the positions, by the durable's logical name, keeps a durable list gives none at its last
// known floor while listedDurables.stands says so (the list names it missing or offline, or
// leaves it out and isGone does not prove it gone, or its selection record proves nothing at this
// read), and serves the lowest floor of each value. A fresh-named durable's position is its
// selected consumer's alone: a consumer its record does not select serves none, and a record that
// moves on to another retires the last one's.
func (f *floorCounter) readPositions(list bus.ConsumerList, isGone func(name string) bool) {
	listed := listedDurablesOf(list)
	for logical, info := range listed.incarnations {
		f.positions[logical] = durablePosition{incarnation: info.Name, floor: info.AckFloor.Stream}
	}
	for logical, position := range f.positions {
		if listed.incarnations[logical] == nil && !listed.stands(logical, position.incarnation, isGone) {
			delete(f.positions, logical)
		}
	}
	positions := map[string]uint64{}
	for logical, position := range f.positions {
		value := servicedurables.Label(logical)
		if lowest, ok := positions[value]; !ok || position.floor < lowest {
			positions[value] = position.floor
		}
	}
	f.series.setPositions(positions)
}

// claim reads the checkpoint from the bucket's leader for a hold under pin and takes it as what the
// counter counts from, with a new owner token that its first commit writes. A checkpoint of a later
// format refuses the floor counting: nothing is counted over it. One that is no checkpoint of any
// format, or whose state is none, is counted over as a new epoch at its revision.
func (f *floorCounter) claim(ctx context.Context, pin string) bool {
	readCtx, cancel := f.within(ctx)
	read, err := f.cfg.store.ReadFloor(readCtx)
	cancel()
	switch {
	case errors.Is(err, censusstate.ErrUnsupportedVersion):
		f.warn("read the floor checkpoint, which is of a later format", err)
		return false
	case errors.Is(err, censusstate.ErrMalformed):
		f.warn("read the floor checkpoint, which is no checkpoint; a new epoch is counted over it", err)
	case err != nil:
		f.warn("read the floor checkpoint", err)
		return false
	}
	state, stream, ok := f.stateOf(read)
	if !ok {
		return false
	}
	f.pin, f.owner, f.claimed, f.at, f.state, f.stream, f.fresh = pin, newFloorOwner(), false, read, state, stream, false
	clear(f.outstanding)
	return true
}

// stateOf is the state read's checkpoint holds and the stream it counts: a new epoch's where read
// holds no checkpoint, or one whose state is no state of any format. It reports false where the
// state is of a later format, which refuses the floor counting.
func (f *floorCounter) stateOf(read censusstate.FloorRead) (*floorState, string, bool) {
	if read.Record == nil {
		return newFloorState(), "", true
	}
	state, err := decodeFloorState(read.Record.State)
	switch {
	case errors.Is(err, errFloorStateUnsupported):
		f.warn("read the floor checkpoint's state, which is of a later format", err)
		return nil, "", false
	case err != nil:
		f.warn("read the floor checkpoint's state, which is no state; a new epoch is counted over it", err)
		return newFloorState(), "", true
	}
	return state, read.Record.Stream, true
}

// settle reads the checkpoint from the bucket's leader where a commit of the counter's could still
// land: a checkpoint carrying an outstanding nonce is that commit, landed, and is published; one
// another owner wrote stops the counting under this pin id; and any other is what the next commit
// is fenced on. It reports whether the counting goes on.
func (f *floorCounter) settle(ctx context.Context) bool {
	readCtx, cancel := f.within(ctx)
	read, err := f.cfg.store.ReadFloor(readCtx)
	cancel()
	if err != nil && !errors.Is(err, censusstate.ErrMalformed) {
		f.warn("read the floor checkpoint back", err)
		return false
	}
	return f.refused(ctx, read)
}

// refused takes current, the leader's checkpoint after a commit of the counter's that did not land
// or whose answer was lost, and reports whether the counting goes on under this pin id: current
// carrying a nonce of the counter's own outstanding commits is that commit, landed, which it takes
// and publishes; a checkpoint whose owner is neither the one the counter's commit was fenced on
// nor its own was claimed by another holder, so the counter stops, never taking that revision as
// its own; and any other, a write of the same owner's or of none, is what the next commit is
// fenced on, counted from again, and publishes nothing.
func (f *floorCounter) refused(ctx context.Context, current censusstate.FloorRead) bool {
	if current.Record != nil && f.outstanding[current.Record.Nonce] {
		state, err := decodeFloorState(current.Record.State)
		if err == nil {
			f.landed(ctx, current, state)
			return true
		}
	}
	fencedOwner := ""
	if f.at.Record != nil {
		fencedOwner = f.at.Record.Owner
	}
	if current.Record != nil && current.Record.Owner != f.owner && current.Record.Owner != fencedOwner {
		f.cfg.logger.Info("another census holder claimed the floor checkpoint; this listener counts no floor until it holds the count again",
			slog.String("pin_id", f.pin), slog.Uint64("revision", current.Revision))
		f.stopped, f.state, f.claimed = f.pin, nil, false
		clear(f.outstanding)
		return false
	}
	state, stream, ok := f.stateOf(current)
	if !ok {
		return false
	}
	if current.Record != nil && current.Record.Owner != f.owner {
		f.claimed = false
	}
	f.at, f.state, f.stream, f.fresh = current, state, stream, false
	return true
}

// commit writes next as the checkpoint over the one the counter last read or committed, with the
// counter's owner token, through floor-before-commit, floor-after-commit-before-publish and
// floor-after-publish: the listener serves the totals it served until the commit has landed and
// is published, and a commit that did not land publishes nothing. A commit whose answer was lost
// is read back by its nonce (censusstate.Store.ResolveFloor), with a wait of its own for each of
// floorResolveRounds reads; a commit that did not land is kept outstanding, since a write still in
// flight can land later, and a later read carrying its nonce is taken as it (refused, settle).
func (f *floorCounter) commit(ctx context.Context, next *floorState) {
	if f.fresh {
		next.EpochStartedAt = time.Now().UTC()
	}
	raw, err := encodeFloorState(next)
	if err != nil {
		f.warn("encode the floor checkpoint", err)
		return
	}
	f.series.withhold()
	f.observe(ctx, barrierFloorBeforeCommit, f.observedAt(f.at))
	commitCtx, cancel := f.within(ctx)
	commit, err := f.cfg.store.CommitFloor(commitCtx, f.at, censusstate.FloorProposal{Stream: f.stream, Owner: f.owner, State: raw})
	cancel()
	for round := 1; errors.Is(err, censusstate.ErrUnresolved) && round <= floorResolveRounds; round++ {
		resolveCtx, cancel := f.within(ctx)
		commit, err = f.cfg.store.ResolveFloor(resolveCtx, commit.Record)
		cancel()
	}
	if commit.Committed && err == nil {
		f.landed(ctx, commit.Current, next)
		return
	}
	f.series.unwithhold()
	if commit.Record.Nonce != "" {
		f.outstanding[commit.Record.Nonce] = true
	}
	if err != nil {
		f.warn("commit the floor checkpoint", err)
		return
	}
	f.refused(ctx, commit.Current)
}

// landed takes read, the checkpoint a commit of the counter's wrote, with state its state, as what
// the counter counts from, and publishes it. The first commit of a new epoch logs it: a key that
// holds no checkpoint of the stream looks the same at a first deployment and after the checkpoint
// was lost, so the line claims neither.
func (f *floorCounter) landed(ctx context.Context, read censusstate.FloorRead, state *floorState) {
	if f.fresh {
		f.cfg.logger.Info("floor checkpoint new epoch",
			slog.String("stream", read.Record.Stream), slog.Uint64("revision", read.Revision),
			slog.Time("epoch_started_at", state.EpochStartedAt), slog.String("earlier_coverage", "unknown"))
	}
	f.at, f.state, f.stream, f.claimed, f.fresh = read, state, read.Record.Stream, true, false
	clear(f.outstanding)
	clear(f.warned)
	report := f.observedAt(read)
	f.observe(ctx, barrierFloorAfterCommitBeforePublish, report)
	f.series.publish(state.pending())
	f.observe(ctx, barrierFloorAfterPublish, report)
}

// observedAt is the floor boundaries' report of read's checkpoint.
func (f *floorCounter) observedAt(read censusstate.FloorRead) observedFloor {
	report := observedFloor{Revision: read.Revision}
	if read.Record != nil {
		report.Nonce = read.Record.Nonce
	}
	return report
}

// sameFloorState reports whether a and b hold the same state.
func sameFloorState(a, b *floorState) bool {
	encodedA, errA := encodeFloorState(a)
	encodedB, errB := encodeFloorState(b)
	return errA == nil && errB == nil && string(encodedA) == string(encodedB)
}

// floorFilters are the filter subjects of a consumer's configuration, none for one that takes the
// whole stream.
func floorFilters(config jetstream.ConsumerConfig) []string {
	if config.FilterSubject != "" {
		return []string{config.FilterSubject}
	}
	return slices.Clone(config.FilterSubjects)
}

// floorMatches reports whether a durable whose filter subjects are filters is handed a message
// stored on subject: one filter that matches it under NATS wildcard rules (bus.SubjectContains), or
// no filter at all.
func floorMatches(filters []string, subject string) bool {
	return len(filters) == 0 || slices.ContainsFunc(filters, func(filter string) bool { return bus.SubjectContains(filter, subject) })
}

// floorCovers reports whether every subject a durable whose filter subjects are filters is handed
// is matched by outer too (floorMatches), so a subject outer does not match matches none of filters.
// No filter at all is `>`, which matches every subject.
func floorCovers(outer, filters []string) bool {
	if len(filters) == 0 {
		return floorMatches(outer, ">")
	}
	return !slices.ContainsFunc(filters, func(filter string) bool { return !floorMatches(outer, filter) })
}

// floorPlan is what one tick does with one tracked durable: the interval (from, through] its
// floor advance classifies, by classifyFilters and against pending, the pending sequences it held
// above from; and the sequences above observeAfter it observes, by observeFilters, while
// observing. A sequence above observedBefore was never read for it, so a hole there is unread.
type floorPlan struct {
	durable *floorDurable
	name    string
	value   string
	// recreated says the classification is of a generation the durable left: what it counts is
	// recreated, and the pending sequences above through are the old generation's, dropped once
	// the plan retires it (retires).
	recreated bool
	// covered says, of a plan that retires the old generation, that the old filters match every
	// subject the replacement's do, so of the sequences the old generation read, only those it
	// held pending can be the replacement's matches that no total holds yet.
	covered bool

	from, through   uint64
	classifyFilters []string
	pending         floorRuns
	next            int

	observing      bool
	observeAfter   uint64
	observedBefore uint64
	observeFilters []string
	observed       floorRuns
	// below is the durable's old generation where a replacement was made below its frontier
	// (floorDurable.Below), which that range's stored sequences and holes are counted against.
	below *floorBelow

	matched, removed, unread uint64
	// took is each hole the plan counted as unread above through, which the durable keeps counted
	// (floorDurable.Counted).
	took []floorSpan
	// lost is how many holes the plan met, of a wider replacement made below the old frontier,
	// between the old generation's starting floor and its frontier, from lostFirst through
	// lostLast: holes that the old generation counted as unread cannot be told from sequences it
	// read as stored and unmatched that the stream removed since, so none of them counts.
	lost, lostFirst, lostLast uint64
}

// classifies reports whether the plan classifies an interval.
func (p *floorPlan) classifies() bool { return p.through > p.from }

// retires reports whether the plan of a recreated durable reaches the replacement's first floor:
// the read retires the old generation there, and the replacement observes on from it.
func (p *floorPlan) retires() bool { return p.recreated && p.observing }

// scanFrom is the lowest sequence the plan needs read, or 0 where it needs none.
func (p *floorPlan) scanFrom(last uint64) uint64 {
	var from uint64
	if p.classifies() {
		from = p.from + 1
	}
	if p.observing && p.observeAfter < last && (from == 0 || p.observeAfter+1 < from) {
		from = p.observeAfter + 1
	}
	return from
}

// stored is one stored message the read handed over. A sequence the durable keeps counted was
// counted as uncounted already, and one the old generation counted below its frontier was counted
// by it (floorBelow), so neither counts again nor is observed.
func (p *floorPlan) stored(sequence uint64, subject string) {
	if sequence > p.from && sequence <= p.through {
		if sequence > p.observedBefore {
			if floorMatches(p.classifyFilters, subject) && !p.durable.Counted.contains(sequence) && !p.below.counted(sequence, subject) {
				p.matched++
			}
			return
		}
		for p.next < len(p.pending) && p.pending[p.next] < sequence {
			p.removed++
			p.next++
		}
		if p.next < len(p.pending) && p.pending[p.next] == sequence {
			p.matched++
			p.next++
		}
		return
	}
	if p.observing && sequence > p.observeAfter && floorMatches(p.observeFilters, subject) && !p.durable.Counted.contains(sequence) && !p.below.counted(sequence, subject) {
		p.observed = append(p.observed, sequence)
	}
}

// holes is the read's holes [first, last]: each hole above from and observedBefore was never read
// for the durable, so its subject is unknown, and it is unread. A plan that retires the old
// generation drops its pending sequences above through, which no floor passed, and the replacement
// observes that range again; so a hole there at or below observedBefore is unread too where the
// old generation held it pending, or, where its filters do not cover the replacement's (covered),
// every one, since the hole's match is then unknown. A hole the durable keeps counted counts in
// neither case (take), and one at or below the old frontier of a replacement made below it counts
// as belowHoles says.
func (p *floorPlan) holes(first, last uint64) {
	if low, high := max(first, p.observeAfter+1), min(last, p.below.end()); p.retires() && high >= low {
		p.belowHoles(low, high)
	}
	if low, high := max(first, p.through+1), min(last, p.observedBefore); p.retires() && high >= low {
		if p.covered {
			start, _ := slices.BinarySearch(p.pending, low)
			end, found := slices.BinarySearch(p.pending, high)
			if found {
				end++
			}
			for _, sequence := range p.pending[start:end] {
				p.take(sequence, sequence)
			}
		} else {
			p.take(low, high)
		}
	}
	first = max(first, p.from+1, p.observedBefore+1)
	if last < first || !p.observing && !p.classifies() {
		return
	}
	if high := min(last, p.below.end()); high >= first {
		p.belowHoles(first, high)
		first = high + 1
	}
	if last >= first {
		p.take(first, last)
	}
}

// belowHoles is the holes first through last at or below the old frontier of a replacement made
// below it (floorBelow): at or below the old generation's starting floor, where nothing was read
// for it, each counts as unread (take); above it the old generation counted each hole it read past
// as unread, so none counts again, and those a wider replacement meets are lost.
func (p *floorPlan) belowHoles(first, last uint64) {
	if high := min(last, p.below.Start); high >= first {
		p.take(first, high)
	}
	if low := max(first, p.below.Start+1); last >= low && p.below.Wider {
		if p.lost == 0 {
			p.lostFirst = low
		}
		p.lost += last - low + 1
		p.lostLast = last
	}
}

// take counts as unread each hole of first through last that the durable does not keep counted,
// and keeps those above through counted, so no later read counts them again.
func (p *floorPlan) take(first, last uint64) {
	p.unread += last - first + 1 - p.durable.Counted.within(first, last)
	if last > p.through {
		p.took = append(p.took, floorSpan{First: max(first, p.through+1), Last: last})
	}
}

// finish ends the classification once the read is done: each pending sequence at or below through
// that the read did not hand over was removed.
func (p *floorPlan) finish() {
	for p.next < len(p.pending) && p.pending[p.next] <= p.through {
		p.removed++
		p.next++
	}
}

// propose is the next state from the counter's state and the list read: the plans of each tracked
// durable (plan), one read of the stream from the lowest sequence a plan needs read through last,
// or through floorReadBound sequences past that sequence where last is further (the plans are then
// made again to that frontier, which the next read goes on from), and the counts each plan made of
// what the read handed over. Past the pending bound, the oldest pending sequence of the durable
// that holds the most is uncounted as bound, in the same state.
func (f *floorCounter) propose(ctx context.Context, listed map[string]*jetstream.ConsumerInfo, missing map[string]bool, isGone func(string) bool, last uint64) (*floorState, error) {
	next, plans := f.plan(listed, missing, isGone, last)
	from := floorScanFrom(plans, last)
	if from != 0 && f.cfg.readBound > 0 && last-from >= uint64(f.cfg.readBound) {
		last = from + uint64(f.cfg.readBound) - 1
		next, plans = f.plan(listed, missing, isGone, last)
		from = floorScanFrom(plans, last)
	}
	if from != 0 {
		previous := from - 1
		readCtx, cancel := context.WithTimeout(ctx, floorReadWait)
		err := f.cfg.consumers.StoredSubjects(readCtx, from, last, func(sequence uint64, subject string) {
			if sequence <= previous {
				return
			}
			for _, plan := range plans {
				if sequence > previous+1 {
					plan.holes(previous+1, sequence-1)
				}
				plan.stored(sequence, subject)
			}
			previous = sequence
		})
		cancel()
		if err != nil {
			return nil, err
		}
		for _, plan := range plans {
			if last > previous {
				plan.holes(previous+1, last)
			}
			plan.finish()
		}
	}
	return f.counted(next, plans, last), nil
}

// floorScanFrom is the lowest sequence a plan of plans needs read through last, or 0 where none
// needs a read.
func floorScanFrom(plans []*floorPlan, last uint64) uint64 {
	var from uint64
	for _, plan := range plans {
		if start := plan.scanFrom(last); start != 0 && (from == 0 || start < from) {
			from = start
		}
	}
	return from
}

// plan is a copy of the counter's state with a plan for each tracked durable, for a read of the
// stream through last: each floor-counted durable listed is tracked from its first read on, at its
// floor; one the list names missing or offline, or leaves out while isGone does not prove it gone,
// keeps its generation and frontier and is observed on; one proved gone keeps its generation and
// frontier and is observed no more. A durable whose Created changed is a generation made again:
// the matching messages between the old generation's frontier and the new one's first floor count
// as recreated, by the old filters, and the old generation stays the one the state keeps until a
// read reaches that first floor. That read drops the old generation's pending sequences above the
// first floor, which the replacement observes again by its own filters, so one of them the stream
// removed counts as unread (floorPlan.holes). A durable whose floor advanced counts the matching
// messages its floor passed above its frontier, through last: a pending sequence the stream still
// holds as floor passed, and one it removed as unread, as is a hole never read.
func (f *floorCounter) plan(listed map[string]*jetstream.ConsumerInfo, missing map[string]bool, isGone func(string) bool, last uint64) (*floorState, []*floorPlan) {
	next := f.state.clone()
	var plans []*floorPlan
	for _, name := range slices.Sorted(maps.Keys(listed)) {
		info := listed[name]
		durable, _ := bus.ServiceDurableOf(info)
		value := servicedurables.Label(durable.Logical)
		if !floorCountedValue(value) {
			continue
		}
		floor, filters := info.AckFloor.Stream, floorFilters(info.Config)
		through := min(floor, last)
		prev := next.Durables[name]
		switch {
		case prev == nil:
			durable := &floorDurable{Created: info.Created, Filters: filters, Frontier: floor, Floor: floor, Start: floor, Observed: floor}
			next.Durables[name] = durable
			plans = append(plans, &floorPlan{durable: durable, name: name, value: value, from: floor, through: floor,
				observing: true, observeAfter: floor, observedBefore: floor, observeFilters: filters})
		case prev.Replacement != nil || (!prev.Created.IsZero() && !info.Created.Equal(prev.Created)):
			if prev.Replacement == nil || !info.Created.Equal(prev.Replacement.Created) {
				first := floor
				if prev.Replacement != nil {
					first = max(first, prev.Replacement.FirstFloor)
				}
				prev.Replacement = &floorReplacement{Created: info.Created, Filters: filters, FirstFloor: first}
			}
			replacement := *prev.Replacement
			reached := min(replacement.FirstFloor, last)
			plan := &floorPlan{durable: prev, name: name, value: value, recreated: true, from: prev.Frontier, through: max(reached, prev.Frontier),
				classifyFilters: prev.Filters, pending: prev.Pending, observedBefore: prev.Observed}
			if replacement.FirstFloor <= last {
				plan.observing, plan.observeAfter, plan.observeFilters = true, replacement.FirstFloor, replacement.Filters
				plan.covered = floorCovers(prev.Filters, replacement.Filters)
				prev.Below = nil
				if replacement.FirstFloor < prev.Frontier {
					prev.Below = &floorBelow{Start: prev.Start, Frontier: prev.Frontier, Filters: slices.Clone(prev.Filters), Wider: !plan.covered}
				}
				plan.below = prev.Below
				prev.Created, prev.Filters, prev.Frontier, prev.Replacement = replacement.Created, replacement.Filters, replacement.FirstFloor, nil
				prev.Start = min(prev.Start, replacement.FirstFloor)
			} else {
				prev.Frontier = plan.through
			}
			plans = append(plans, plan)
			prev.Floor, prev.Gone = floor, false
		default:
			plan := &floorPlan{durable: prev, name: name, value: value, from: prev.Frontier, through: max(prev.Frontier, through),
				classifyFilters: filters, pending: prev.Pending, observedBefore: prev.Observed,
				observing: true, observeAfter: max(prev.Observed, through), observeFilters: filters, below: prev.Below}
			plans = append(plans, plan)
			if prev.Created.IsZero() {
				prev.Created = info.Created
			}
			prev.Filters, prev.Floor, prev.Gone = filters, floor, false
			prev.Frontier = plan.through
		}
	}
	for _, name := range slices.Sorted(maps.Keys(next.Durables)) {
		durable := next.Durables[name]
		if listed[name] != nil || durable.Gone {
			continue
		}
		if !missing[name] && isGone(name) {
			durable.Gone = true
			continue
		}
		plans = append(plans, &floorPlan{durable: durable, name: name, value: servicedurables.Label(name), from: durable.Frontier, through: durable.Frontier,
			pending: durable.Pending, observedBefore: durable.Observed, observing: true, observeAfter: durable.Observed, observeFilters: durable.Filters, below: durable.Below})
	}
	return next, plans
}

// counted is next with what each of plans counted of the read through last, the state's read
// frontier at last, and the pending bound applied.
func (f *floorCounter) counted(next *floorState, plans []*floorPlan, last uint64) *floorState {
	for _, plan := range plans {
		durable := plan.durable
		retired := plan.retires()
		kept := durable.Pending
		if plan.classifies() || retired {
			kept = slices.DeleteFunc(slices.Clone(kept), func(sequence uint64) bool { return sequence <= plan.through || retired })
		}
		durable.Pending = append(kept, plan.observed...)
		durable.Counted = durable.Counted.union(plan.took...).above(durable.Frontier)
		if retired {
			durable.Observed = last
		} else {
			durable.Observed = max(durable.Observed, last)
		}
		if durable.Below != nil && durable.Observed >= durable.Below.Frontier {
			durable.Below = nil
		}
		if plan.lost > 0 {
			f.warnLost(plan)
		}
		if plan.recreated {
			next.addUncounted(plan.value, floorUncountedRecreated, plan.matched+plan.removed)
		} else {
			next.addFloorPassed(plan.value, plan.matched)
			next.addUncounted(plan.value, floorUncountedUnread, plan.removed)
		}
		next.addUncounted(plan.value, floorUncountedUnread, plan.unread)
	}
	next.ReadFrontier = last
	f.bound(next)
	return next
}

// warnLost logs, once until the counter next commits, the holes a wider replacement made below the
// old frontier met that count nowhere (floorPlan.lost): the one case the floor counting cannot count
// exactly, so it is not lost in silence.
func (f *floorCounter) warnLost(plan *floorPlan) {
	key := fmt.Sprintf("lost %s %d-%d", plan.name, plan.lostFirst, plan.lostLast)
	if f.warned[key] {
		return
	}
	f.warned[key] = true
	f.cfg.logger.Warn("floor counting: a replacement made below its old frontier, whose filters match more than the old ones, meets holes it cannot count",
		slog.String("durable", plan.name), slog.Uint64("first", plan.lostFirst), slog.Uint64("last", plan.lostLast), slog.Uint64("holes", plan.lost))
}

// bound keeps the durables within the counter's bound, which each pending sequence and each span
// of counted sequences takes one of. While they hold more, the durable that holds the most, the
// first of them by name where several hold as many, closes its lowest entries into one span
// (floorDurable.closeLowest), as many as frees the excess or all it holds. So its oldest pending
// sequences go first, and each sequence between them that no span held counts as uncounted for
// bound once, matching or not: past the bound, bound is an upper bound, as unread is for a hole,
// rather than leave a sequence that did match counted nowhere. A durable with one entry closes
// nothing, so a bound below the number of durables can stay passed.
func (f *floorCounter) bound(state *floorState) {
	names := slices.Sorted(maps.Keys(state.Durables))
	for excess := state.held() - f.cfg.bound; excess > 0; excess = state.held() - f.cfg.bound {
		most := ""
		for _, name := range names {
			if held := state.Durables[name].held(); held > 1 && (most == "" || held > state.Durables[most].held()) {
				most = name
			}
		}
		if most == "" {
			return
		}
		durable := state.Durables[most]
		state.addUncounted(servicedurables.Label(most), floorUncountedBound, durable.closeLowest(min(excess+1, durable.held())))
	}
}

// closeLowest closes the durable's n lowest entries, pending sequences and spans of counted
// sequences alike, into one span of counted sequences, and answers how many of its sequences no
// span held before: the pending sequences it closes and the sequences between the entries.
func (d *floorDurable) closeLowest(n int) uint64 {
	var first, last, held uint64
	pending, spans := 0, 0
	for taken := range n {
		var low, high uint64
		if pending == len(d.Pending) || spans < len(d.Counted) && d.Counted[spans].First < d.Pending[pending] {
			low, high = d.Counted[spans].First, d.Counted[spans].Last
			held += high - low + 1
			spans++
		} else {
			low, high = d.Pending[pending], d.Pending[pending]
			pending++
		}
		if taken == 0 {
			first = low
		}
		last = high
	}
	d.Pending = d.Pending[pending:]
	d.Counted = d.Counted[spans:].union(floorSpan{First: first, Last: last})
	return last - first + 1 - held
}
