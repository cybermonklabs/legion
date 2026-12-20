package main

// The stream census's frontier engine: the batch loop of a listener that pulls the census durable
// and, while the server pins it, counts each stored message once against the census's committed
// record (docs/architecture.md, "Each batch", "The start rule", "A new baseline and a lost
// record"). It only measures: it reads the stream, writes the census record and acknowledges on
// the census durable, and nothing here delivers, sweeps or relays.

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/censusstate"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/logging"
)

const (
	// censusRetryWait is the engine's pause before it tries again what failed: its opening of the
	// census, a fetch that ended with an error, and a read back of a commit whose answer was lost.
	censusRetryWait = time.Second
	// censusResendWait is the pause before a commit is sent again, after its answer was lost and
	// the leader's read showed that neither it nor any other write had landed.
	censusResendWait = 100 * time.Millisecond
	// censusCommitRounds bounds each of the engine's retries around one commit: the sends of a
	// commit whose answers are lost, the reads back of one of them, the start rule's runs over
	// commits other writers refuse, and a counted batch's commits over refusals while it still
	// holds the pin. Past it the batch in hand is left unacknowledged and comes back.
	censusCommitRounds = 3
)

var (
	// errCensusNotPinned is the start rule's answer where the durable's pinned client is not the
	// pin id of the batch in hand: this listener does not hold the count.
	errCensusNotPinned = errors.New("the census durable's pinned client is not this batch's pin id")
	// errCensusAwaitedOverBound is the start rule's answer where the awaited list it would commit
	// holds more sequences than a record takes (censusstate.MaxAwaited): it commits nothing, and
	// the list is never cut.
	errCensusAwaitedOverBound = errors.New("the awaited list would hold more sequences than a census record takes")
	// errCensusCommitNotLanded is a commit that did not land in censusCommitRounds sends or runs,
	// each of whose answers was lost or refused.
	errCensusCommitNotLanded = errors.New("the census commit did not land")
)

// censusFrontierConfig is what a census frontier engine is built over.
type censusFrontierConfig struct {
	// store is the census store the engine reads and commits the census record through.
	store *censusstate.Store
	// consumers carries the census durable's calls: its make, its info, its pull and the
	// acknowledgements, the stream's consumer list and the stream's identity and first sequence.
	consumers *bus.SessionConsumers
	// client reads the stream's stored messages for the start rule (bus.Client.NextStoredMessage).
	client *bus.Client
	// judge prepares the count of every message of a batch over durables, the engine's reads of
	// the consumer list, or answers errCensusNotReady (judgeCensusBatch over the listener's copies).
	judge  func(ctx context.Context, durables *censusDurables, batch []bus.CensusMessage) ([]censusCount, error)
	logger *logging.Logger
	// pinnedTTL is the PinnedTTL the engine makes the census durable with; a fetch waits a third
	// of it.
	pinnedTTL time.Duration
	// listInterval is how often the engine reads the stream's consumer list
	// (ENVOY_STREAM_CENSUS_LIST_INTERVAL).
	listInterval time.Duration
	// requestWait bounds each request the engine makes but the fetch, which the durable's own
	// PinnedTTL bounds, and retryWait is its pause before it tries again what failed
	// (censusRetryWait).
	requestWait time.Duration
	retryWait   time.Duration
}

// censusCandidate is a commit of this engine that had not landed when the engine last read the
// record and can still land: revision is the revision it is fenced on, the only one it can land
// over, and reset says its landing starts a new count after a lost record, which this listener
// then counts in envoy_stream_census_resets_total.
type censusCandidate struct {
	revision uint64
	reset    bool
}

// censusFrontier is one listener's census frontier engine (run). One goroutine, the batch loop's,
// reads and writes every field from series on, so no commit runs beside another and nothing the
// list tick does runs beside a batch.
type censusFrontier struct {
	cfg censusFrontierConfig
	// durables is the engine's own reads of the stream's consumer list, which judge counts each
	// batch's service durables by.
	durables censusDurables
	// observe is where the engine reports each boundary of a batch: the observation build's
	// barriers and reports (observeCensus), which every other build passes at once.
	observe func(ctx context.Context, boundary string, census observedCensus)
	// readInfo reads the census durable's info (bus.SessionConsumers.CensusInfo); every read of
	// it goes through info.
	readInfo func(ctx context.Context) (bus.CensusInfo, error)
	// atListRead runs at each list tick right after a read of the stream's consumer list that
	// answered, in the batch loop's goroutine and between two batches, so no commit of this
	// engine runs beside it: the removal pass of the awaited sequences and the tail rule
	// (classifyAtListRead).
	atListRead func(ctx context.Context, list bus.ConsumerList)
	// atLoss runs each time the engine stops holding the count (lose), in the batch loop's
	// goroutine: the floor counting's release (floorCounter.release), so a listener whose pin
	// moved, lapsed or was given up serves no position sample from that moment.
	atLoss func()
	// listClock is the clock of the list tick's schedule (censusListClock): the real one, or the
	// observation build's controlled clock.
	listClock clock.Clock

	// stop is closed once the listener stops (stopPulling): the loop sends no fetch after it, and
	// stopFetch then cancels fetchCtx, the context of every fetch, so a fetch in flight ends while
	// the engine's commits keep the run's context.
	// owed is held while the engine owes a record: from the count of a batch until every message
	// it observed is recorded, a batch whose commit could not be made included, or until its hold
	// of the count ends (owes, settleOwed). A stop waits for it (drain), and then keeps it, so the
	// loop counts no batch after the stop. done is closed once run has returned.
	stop      chan struct{}
	stopOnce  sync.Once
	fetchCtx  context.Context
	stopFetch context.CancelFunc
	owed      chan struct{}
	drainOnce sync.Once
	done      chan struct{}

	// series is the census's series, which run is given.
	series *streamCensusSeries
	// pull is the engine's pull of the census durable, which keeps the pin id the server gave it.
	pull *bus.CensusPull
	// reopen says the loop must open the census again before its next fetch: the connection the
	// pull was opened on was replaced, the durable is gone, or the record is one this build does
	// not read.
	reopen bool
	// at is the census record the engine last read or wrote: the next commit is fenced on it.
	at censusstate.FrontierRead
	// pin is the pin id of the hold the start rule last ran for, empty while the listener holds
	// no count. started says the start rule has run for it and every message delivered since is
	// recorded, acknowledged or in hand: a batch the engine left unacknowledged, and a fetch that
	// ended with an error, clear it, since messages delivered then are above the frontier and on
	// no list until the start rule runs again and awaits them.
	pin     string
	started bool
	// listed says the engine has read the consumer list once; listTimer, on listClock, fires when
	// the next read is due, a list interval after the last read that answered; and listOwed says
	// it fired and no read has answered since, so the next list tick reads again.
	listed    bool
	listTimer clock.Timer
	listOwed  bool
	// outstanding is each commit of this engine that can still land, by its nonce
	// (censusCandidate): a later read of the record carrying one of them is that commit, landed.
	outstanding map[string]censusCandidate
	// observed is each sequence the engine observed in its series in a batch it has not seen
	// recorded: a batch whose commit could not be made is delivered again, and is then recorded
	// with no second observation, or is recorded by the stop (recordObserved). A sequence leaves
	// once a commit of the engine's records it, or once the record shows it classified: by a
	// start, a removal pass or the tail rule of this engine, or by another's commit
	// (forgetRecorded).
	observed map[uint64]struct{}
	// owes says the loop holds owed: the engine owes the record of a batch it counted, or of a
	// message it observed and has not seen recorded, while it holds the count (settleOwed).
	owes bool
	// warned is each step whose failure the engine has logged since it last settled a batch, so
	// a failure that repeats at every fetch is logged once.
	warned map[string]bool
}

// newCensusFrontier is a census frontier engine over cfg that has sent nothing: run starts it.
func newCensusFrontier(cfg censusFrontierConfig) *censusFrontier {
	fetchCtx, stopFetch := context.WithCancel(context.Background())
	e := &censusFrontier{
		cfg:         cfg,
		observe:     observeCensus,
		atLoss:      func() {},
		listClock:   censusListClock(),
		stop:        make(chan struct{}),
		fetchCtx:    fetchCtx,
		stopFetch:   stopFetch,
		owed:        make(chan struct{}, 1),
		done:        make(chan struct{}),
		outstanding: map[string]censusCandidate{},
		observed:    map[uint64]struct{}{},
		warned:      map[string]bool{},
	}
	e.readInfo = cfg.consumers.CensusInfo
	e.atListRead = e.classifyAtListRead
	e.durables.logger = cfg.logger
	return e
}

// run is the census's batch loop, which returns once the listener stops (stopPulling) or ctx ends.
// It opens the census, which writes a new baseline and makes the durable where neither exists
// (open), reads the stream's consumer list once before its first batch, and then fetches, and
// counts each batch it is handed (count), until a fetch says the census must be opened again.
// Stopping cancels the fetch without cancelling the commits, so a batch fetched across the stop
// is left uncounted for the next holder. Once the listener stops, run records what the engine
// observed and has not seen recorded before it returns (recordObserved).
func (e *censusFrontier) run(ctx context.Context, series *streamCensusSeries) {
	defer close(e.done)
	endFetch := context.AfterFunc(ctx, e.stopFetch)
	defer endFetch()
	defer e.stopFetch()
	defer func() {
		if e.listTimer != nil {
			e.listTimer.Stop()
		}
	}()
	e.series = series
	for !e.stopping(ctx) {
		if !e.open(ctx) {
			if !e.pause(ctx, e.cfg.retryWait) {
				break
			}
			continue
		}
		e.pullBatches(ctx)
	}
	e.recordObserved(ctx)
}

// stopPulling cancels the fetch in flight without cancelling the commits, so the engine can
// record what it owes before the session-consumer connection drains. It waits for nothing.
func (e *censusFrontier) stopPulling() {
	e.stopOnce.Do(func() {
		close(e.stop)
		e.stopFetch()
	})
}

// drain stops the loop's pulling and waits until the engine owes no record (owed): a batch it
// counted before the stop is committed and acknowledged, and the messages of a batch whose commit
// could not be made, which the server has not delivered again, are recorded once the loop has
// stopped (recordObserved), so the next holder counts none of them. The wait has no deadline of its
// own: it ends once that record lands, once the engine's hold of the count ends by its pin rule,
// after which the next holder counts those messages again, or once run has returned; past that,
// only the end of the process ends it. The stop cancels a fetch in flight, which holds nothing
// counted, so the engine makes the record it owes at once. Where it owes no record, the drain
// returns at once. Only the first call waits.
func (e *censusFrontier) drain() {
	e.stopPulling()
	e.drainOnce.Do(func() {
		select {
		case e.owed <- struct{}{}:
		case <-e.done:
		}
	})
}

// stopping reports whether the loop must end: the listener stops, or ctx has ended.
func (e *censusFrontier) stopping(ctx context.Context) bool {
	select {
	case <-e.stop:
		return true
	case <-ctx.Done():
		return true
	default:
		return false
	}
}

// pause waits d, and reports false when the loop must end first (stopping).
func (e *censusFrontier) pause(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-e.stop:
		return false
	case <-ctx.Done():
		return false
	}
}

// within is ctx bounded by the engine's request wait.
func (e *censusFrontier) within(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, e.cfg.requestWait)
}

// warn logs, once until the engine next settles a batch (calm), that step failed with err. What
// the engine does not complete it tries again: at its next opening of the census, or with the
// batch the server delivers again.
func (e *censusFrontier) warn(step string, err error) {
	if e.warned[step] {
		return
	}
	e.warned[step] = true
	e.cfg.logger.Warn("the census could not "+step+"; it tries again", slog.String("error", err.Error()))
}

// calm forgets the failures warn has logged, so the next one of each step is logged again.
func (e *censusFrontier) calm() {
	clear(e.warned)
}

// nonce is the nonce of the census record the engine holds, empty while it holds none.
func (e *censusFrontier) nonce() string {
	if e.at.Record == nil {
		return ""
	}
	return e.at.Record.Nonce
}

// open reads the census record and the census durable before it creates either, and opens the
// engine's pull. It first gives up any hold of the count (lose), since the pull it opens carries
// no pin id yet. A record that names another stream than the one the census reads is no record
// of this one (ofThisStream). With no record and no durable it writes a new baseline and only then
// makes the durable (newBaseline); with a record and no durable, as a start that ended between the
// two leaves them, it makes the durable, whose messages at or below the record's frontier then come
// again and count nothing. With a durable and no record the record was lost: the listener the
// server pins starts a new count at its start rule, so nothing is written here. It reports false,
// having logged why, where a read, the baseline, the make or the pull's open failed.
func (e *censusFrontier) open(ctx context.Context) bool {
	e.lose("the census opens its durable again")
	read, err := e.readRecord(ctx)
	if err != nil {
		e.warn("read the census record", err)
		return false
	}
	read, stream, first, err := e.ofThisStream(ctx, read)
	if err != nil {
		if !errors.Is(err, bus.ErrNoStreamID) {
			e.warn("read the stream's identity and first sequence", err)
		}
		return false
	}
	_, err = e.info(ctx)
	switch {
	case errors.Is(err, bus.ErrCensusConsumerNotFound):
		if read.Record == nil && !e.newBaseline(ctx, read, stream, first) {
			return false
		}
		makeCtx, cancel := e.within(ctx)
		err := e.cfg.consumers.MakeCensusConsumer(makeCtx, e.cfg.pinnedTTL)
		cancel()
		if err != nil {
			e.warn("make the census durable", err)
			return false
		}
		e.cfg.logger.Info("the census durable is made", slog.String("durable", bus.CensusDurable), slog.String("pinned_ttl", e.cfg.pinnedTTL.String()))
	case err != nil:
		e.warn("read the census durable", err)
		return false
	}
	openCtx, cancel := e.within(ctx)
	pull, err := e.cfg.consumers.OpenCensus(openCtx)
	cancel()
	if err != nil {
		e.warn("open the census durable's pull", err)
		return false
	}
	e.pull, e.reopen = pull, false
	return true
}

// newBaseline writes the record of a new baseline over read, a read that found no record of this
// stream while the stream holds no census durable: its sequence is first, the stream's first
// sequence as the stream read that named stream gave it, its frontier max(first, 1) - 1, so a
// stream never written starts at 0, its uncounted total 0 and its awaited list empty, written
// where read found the key: over nothing, a marker, or another stream's record. That no record
// and no durable are there does not say this is a first deployment: the line it logs claims a new
// baseline alone. It reports whether a record is there for the durable to be made after: the one
// it wrote, or the one another listener's write left when it refused this one.
func (e *censusFrontier) newBaseline(ctx context.Context, read censusstate.FrontierRead, stream string, first uint64) bool {
	baseline := censusstate.Baseline{Stream: stream, Sequence: first, Frontier: max(first, 1) - 1}
	landed, current, err := e.write(ctx, read, false, func(ctx context.Context) (censusstate.FrontierCommit, error) {
		return e.cfg.store.StartBaseline(ctx, read, baseline)
	})
	switch {
	case err != nil:
		e.warn("write the record of a new baseline", err)
		return false
	case landed:
		e.cfg.logger.Info("census new baseline",
			slog.String("stream", current.Record.Stream),
			slog.Uint64("baseline_sequence", current.Record.BaselineSequence),
			slog.Time("baseline_written_at", current.Record.BaselineWrittenAt),
			slog.Uint64("frontier", current.Record.Frontier),
			slog.String("earlier_coverage", "unknown"))
		return true
	}
	return current.Record != nil
}

// ofThisStream reads the stream's identity (bus.StreamIDMetadataKey) and first sequence with one
// stream read, and answers read as a read of this stream's record: as it is where its record names
// this stream or it found none, and with no record where its record names another stream. Such a
// record's frontier and awaited sequences are places in a stream that is gone, so it is no record
// of this one; the read keeps its revision, so a new baseline or a new count is written over it,
// fenced where it stands. The sequences this engine observed and did not see recorded were of that
// other stream, whose sequences a new stream starts again at 1, so they are forgotten. It logs
// both identities.
//
// A stream that carries no identity proves nothing: its error is bus.ErrNoStreamID, logged once
// until the engine next settles a batch, and the caller then commits, writes and counts nothing
// and acknowledges nothing. The stream's keeper adds a missing identity, and a later read decides.
// An empty identity is no identity, so it never matches a record's.
func (e *censusFrontier) ofThisStream(ctx context.Context, read censusstate.FrontierRead) (censusstate.FrontierRead, string, uint64, error) {
	streamCtx, cancel := e.within(ctx)
	stream, first, err := e.cfg.consumers.StreamIDAndFirstSequence(streamCtx)
	cancel()
	if err == nil && stream == "" {
		err = bus.ErrNoStreamID
	}
	if errors.Is(err, bus.ErrNoStreamID) && !e.warned["no stream identity"] {
		e.warned["no stream identity"] = true
		e.cfg.logger.Warn("the stream carries no identity, so the census cannot tell whether its record is this stream's; it commits, counts and acknowledges nothing until a read finds one",
			slog.String("metadata_key", bus.StreamIDMetadataKey))
	}
	if err != nil || read.Record == nil || read.Record.Stream == stream {
		return read, stream, first, err
	}
	if key := "another stream " + read.Record.Stream; !e.warned[key] {
		e.warned[key] = true
		e.cfg.logger.Warn("the census record names another stream than the one the census reads; it is no record of this one, and the census starts its count on this stream",
			slog.String("record_stream", read.Record.Stream), slog.String("stream", stream),
			slog.Uint64("revision", read.Revision), slog.Uint64("record_frontier", read.Record.Frontier))
	}
	clear(e.observed)
	return censusstate.FrontierRead{Epoch: read.Epoch, Revision: read.Revision}, stream, first, nil
}

// readRecord reads the census record from the bucket's leader (censusstate.Store.ReadFrontier).
// A value that is no record of this format reads as no record at its revision, which a new
// count replaces; a later format's record is an error, over which the engine writes nothing. A
// read that answered settles the commits of this engine that could still land (settleOutstanding).
func (e *censusFrontier) readRecord(ctx context.Context) (censusstate.FrontierRead, error) {
	readCtx, cancel := e.within(ctx)
	defer cancel()
	read, err := e.cfg.store.ReadFrontier(readCtx)
	if errors.Is(err, censusstate.ErrMalformed) {
		if !e.warned["malformed"] {
			e.warned["malformed"] = true
			e.cfg.logger.Warn("the value under the census record's key is no record of its format; the census takes the record as lost",
				slog.Uint64("revision", read.Revision), slog.String("error", err.Error()))
		}
		err = nil
	}
	if err != nil {
		return read, err
	}
	e.settleOutstanding(read)
	return read, nil
}

// info reads the census durable's info and sets envoy_stream_census_pending from it. An info that
// answers that the stream holds no census durable has the loop open the census again (reopen):
// the durable was deleted, with its stream or alone.
func (e *censusFrontier) info(ctx context.Context) (bus.CensusInfo, error) {
	infoCtx, cancel := e.within(ctx)
	defer cancel()
	info, err := e.readInfo(infoCtx)
	switch {
	case err == nil:
		e.series.setPending(info.NumPending + uint64(info.NumAckPending))
	case errors.Is(err, bus.ErrCensusConsumerNotFound):
		e.reopen = true
	}
	return info, err
}

// pullBatches is the loop of fetches on the pull open gave: census-before-fetch, then the list
// tick where one is due (listDue), then the fetch, then the batch's count. It returns when the
// loop must end, cancelling a fetch in flight at the stop, or the census must be opened again.
//
// The server's 423 answer to a fetch (bus.ErrCensusHoldLost) is a loss of the hold and nothing
// more: the loop goes on, and its next pin gain runs the start rule. Any other error of a fetch
// can follow messages the server delivered and the fetch dropped, so the start rule runs again
// before the next count; the loop pauses, reads the durable's info, and opens the census again
// where the connection was replaced or the info finds the durable gone (info), deleted alone or
// with its stream. Any other read of the info that finds it gone opens the census again too.
func (e *censusFrontier) pullBatches(ctx context.Context) {
	for !e.reopen {
		if e.stopping(ctx) {
			return
		}
		e.observe(ctx, barrierCensusBeforeFetch, observedCensus{Nonce: e.nonce()})
		if e.stopping(ctx) {
			return
		}
		if e.listDue() {
			e.listTick(ctx)
		}
		if e.reopen || e.stopping(ctx) {
			return
		}
		began := time.Now()
		batch, err := e.pull.Fetch(e.fetchCtx)
		if e.stopping(ctx) {
			return
		}
		switch {
		case errors.Is(err, bus.ErrCensusHoldLost):
			e.lose("the server answered that it no longer pins this listener's pin id")
		case err != nil:
			e.started = false
			e.warn("fetch the census", err)
			if !e.pause(ctx, e.cfg.retryWait) {
				return
			}
			if _, _ = e.info(ctx); errors.Is(err, nats.ErrConnectionClosed) {
				e.reopen = true
			}
		case len(batch) > 0:
			e.count(ctx, batch, began)
		}
	}
}

// lose records that this listener no longer holds the count, logging why once for each hold. The
// floor counting forgets its hold at once (atLoss), so the listener serves no position sample from
// here on, though the totals of the committed checkpoint stay served; and the engine owes no record
// any more (settleOwed): a batch it observed and has not recorded is the next holder's to count.
func (e *censusFrontier) lose(why string) {
	if e.pin != "" {
		e.cfg.logger.Info("the census no longer holds the count", slog.String("pin_id", e.pin), slog.String("reason", why))
	}
	e.pin, e.started = "", false
	e.atLoss()
	e.settleOwed()
}

// listDue reports whether a list tick is owed before the next fetch: the engine has read the
// consumer list never, or listTimer has fired since the last read that answered.
func (e *censusFrontier) listDue() bool {
	if e.listTimer != nil {
		select {
		case <-e.listTimer.C():
			e.listOwed = true
		default:
		}
	}
	return !e.listed || e.listOwed
}

// listTick is one tick of the consumer list's schedule, in the batch loop's goroutine and
// between two batches: one whole read of the stream's consumer list, counted in
// envoy_stream_census_list_reads_total, with the selection record of each fresh-named service
// durable read beside it, all within one request wait (bus.SessionConsumers.ReadSelections), and
// taken as the service durables every batch is judged by from here on (censusDurables.read), where
// a durable the read leaves out stays until its own info answers that the server holds none. The
// read's entry of the census durable is that durable's info, so it sets
// envoy_stream_census_pending too. A read that answered arms the next one a list interval later on
// listClock, and runs atListRead with the selections it read, whose removal pass or tail rule can
// record the last message the engine owed (settleOwed). A read that failed leaves the durables as
// they were, counts no read, and is made again before the next fetch.
func (e *censusFrontier) listTick(ctx context.Context) {
	listCtx, cancel := e.within(ctx)
	list, err := e.cfg.consumers.ListConsumers(listCtx)
	cancel()
	if err != nil {
		e.listOwed = true
		e.warn("read the stream's consumer list", err)
		return
	}
	e.series.listRead()
	selectCtx, cancel := e.within(ctx)
	list.Selections = e.cfg.consumers.ReadSelections(selectCtx, list, e.durables.tracked())
	cancel()
	e.durables.read(list, func(name string) bool {
		goneCtx, cancel := e.within(ctx)
		defer cancel()
		gone, err := e.cfg.consumers.ConsumerGone(goneCtx, name)
		return err == nil && gone
	})
	if i := slices.IndexFunc(list.Consumers, func(info *jetstream.ConsumerInfo) bool { return info.Name == bus.CensusDurable }); i >= 0 {
		e.series.setPending(list.Consumers[i].NumPending + uint64(list.Consumers[i].NumAckPending))
	}
	if e.listTimer != nil {
		e.listTimer.Stop()
	}
	e.listed, e.listOwed, e.listTimer = true, false, e.listClock.NewTimer(e.cfg.listInterval)
	e.atListRead(ctx, list)
	e.settleOwed()
}

// classifyAtListRead is what a listener that holds a pin id runs at each read of the consumer
// list (atListRead): the removal pass of the record's awaited sequences, then the tail rule. It
// reads the census record from the bucket's leader, then the stream's identity and last sequence
// L, then the census durable's info, and does nothing more where the bucket holds no record of
// this stream, which the start rule settles, or where the durable pins another client than the
// engine's pin id. A listener whose pin moved or lapsed while it waited keeps its pin id until its
// next fetch, and a commit of its on a record another holder's start wrote would land, so a
// message that holder counted would count again. The info is read after the record: a holder that
// gains the pin after that read makes its start commit after the record read, which then refuses
// this engine's commits. Each commit it makes is fenced on the read it was made from, so where a
// batch's commit, a start or another listener classified the same sequences first, it is refused
// and counts nothing: each sequence is classified once.
func (e *censusFrontier) classifyAtListRead(ctx context.Context, _ bus.ConsumerList) {
	if e.pin == "" {
		return
	}
	read, err := e.readRecord(ctx)
	if err != nil {
		e.warn("read the census record at a read of the consumer list", err)
		return
	}
	if read.Record == nil {
		return
	}
	streamCtx, cancel := e.within(ctx)
	stream, last, err := e.cfg.client.StreamIDAndLastSequence(streamCtx)
	cancel()
	switch {
	case errors.Is(err, bus.ErrNoStreamID):
		return
	case err != nil:
		e.warn("read the stream's identity and last sequence", err)
		return
	case stream != read.Record.Stream:
		return
	}
	info, err := e.info(ctx)
	switch {
	case err != nil:
		e.warn("read the census durable at a read of the consumer list", err)
		return
	case info.PinnedClientID != e.pin:
		return
	}
	if read, ok := e.removalPass(ctx, read); ok {
		e.tailRule(ctx, read, last, info)
	}
}

// removalPass proves, for each awaited sequence of read's record, whether the stream still holds
// it, with the start rule's proof (reconcile). Where one is proved removed, one commit takes the
// removed sequences off the awaited list and grows the uncounted total by them, but those this
// engine observed in a batch it could not record: they are in its histograms already, so the
// commit records them as counted (uncountedOf), and they stay in observed until it lands
// (forgetRecorded). A get that proves nothing keeps its sequence and every later one on the list.
// It answers the record as it stands and true where every get answered and the commit, if one was
// made, landed.
func (e *censusFrontier) removalPass(ctx context.Context, read censusstate.FrontierRead) (censusstate.FrontierRead, bool) {
	record := *read.Record
	retained, removed, proveErr := e.reconcile(ctx, record.Awaited)
	if proveErr != nil {
		e.warn("prove the removal of an awaited message at a read of the consumer list", proveErr)
		retained = append(retained, record.Awaited[len(retained)+len(removed):]...)
	}
	if len(removed) == 0 {
		return read, proveErr == nil
	}
	update := censusstate.FrontierUpdate{Frontier: record.Frontier, Awaited: retained, Uncounted: record.Uncounted + e.uncountedOf(removed)}
	landed, current, err := e.write(ctx, read, false, func(ctx context.Context) (censusstate.FrontierCommit, error) {
		return e.cfg.store.CommitFrontier(ctx, read, update)
	})
	if err != nil {
		e.warn("commit the removal of awaited messages", err)
		return read, false
	}
	if !landed {
		return read, false
	}
	e.forgetRecorded()
	return current, proveErr == nil
}

// tailRule counts the messages the stream removed past the frontier F of read's record before
// the census read them, which no later batch would show as holes where nothing is stored after
// them. last is the stream's last sequence L, and info the census durable's info, read after L,
// so a message stored between the two reads shows as pending. Where L is above F and the durable
// has nothing pending and nothing unacknowledged, it asks the stream's leader for the next stored
// message at or after F + 1 (nextStored): the consumer's counts are a hint only, since its leader
// and the stream's can stand at different positions. A message at or below L advances nothing.
// None, or one above L, proves (F, L] removed: one commit moves F to L and grows the uncounted
// total by those sequences, but those this engine observed (holesIn). Any other answer advances
// nothing.
func (e *censusFrontier) tailRule(ctx context.Context, read censusstate.FrontierRead, last uint64, info bus.CensusInfo) {
	record := *read.Record
	if last <= record.Frontier || info.NumPending != 0 || info.NumAckPending != 0 {
		return
	}
	switch next, err := e.nextStored(ctx, record.Frontier+1); {
	case errors.Is(err, nats.ErrMsgNotFound):
	case err != nil:
		e.warn("ask the stream for the next stored message past the frontier", err)
		return
	case next <= last:
		return
	}
	update := censusstate.FrontierUpdate{Frontier: last, Awaited: record.Awaited, Uncounted: record.Uncounted + e.holesIn(record.Frontier, last, nil)}
	landed, _, err := e.write(ctx, read, false, func(ctx context.Context) (censusstate.FrontierCommit, error) {
		return e.cfg.store.CommitFrontier(ctx, read, update)
	})
	switch {
	case err != nil:
		e.warn("commit the tail rule", err)
	case landed:
		e.forgetRecorded()
	}
}

// count takes one batch a fetch that began at began handed over, in this order:
//
//   - A pin gain. A batch under a pin id other than the one the engine holds, or the first after
//     the engine left a batch unacknowledged, runs the start rule before anything is counted
//     (start), then passes census-after-start, and a pin gain reads the consumer list.
//   - The judgment. Every count of the batch is prepared (judge), or none: a batch that is not
//     ready is left unacknowledged with nothing observed or committed.
//   - The pin check. Where the fetch began more than its wait and a second ago, the batch counts
//     only if the durable's pinned client is still its pin id.
//   - The classified messages. A message at or below the frontier that the awaited list does not
//     hold was committed by an earlier holder: it counts nothing and is acknowledged.
//   - The count, the commit and the acknowledgement. Each other message is observed once in the
//     series, and one this engine observed before, in a batch it could not record, is not
//     observed again; census-before-commit; one commit records the batch (record);
//     census-after-commit; and only then is the batch acknowledged.
//
// Each end is reported as census-batch-settled. A stop waits for a batch from its count to its
// acknowledgement, or, where its commit could not be made, until the stop records it (drain,
// recordObserved); a batch not yet counted when the stop comes is left.
func (e *censusFrontier) count(ctx context.Context, fetched []bus.CensusMessage, began time.Time) {
	defer e.settleOwed()
	batch := censusBatch(fetched)
	pin := batch[len(batch)-1].PinID
	report := observedCensus{FirstSeq: batch[0].Sequence, LastSeq: batch[len(batch)-1].Sequence}
	settle := func(end string) {
		report.Nonce, report.End = e.nonce(), end
		e.observe(ctx, observationCensusBatchSettled, report)
	}
	leave := func(step string, err error) {
		e.started = false
		if !errors.Is(err, bus.ErrNoStreamID) {
			e.warn(step, err)
		}
		settle(censusEndLeft)
	}
	if pin == "" || slices.ContainsFunc(batch, func(message bus.CensusMessage) bool { return message.PinID != pin }) {
		leave("tell the pin id of a batch", errors.New("its messages carry no pin id, or more than one"))
		return
	}

	if gained := pin != e.pin; gained || !e.started {
		e.started = false
		switch _, err := e.start(ctx, pin, report.LastSeq, nil); {
		case errors.Is(err, errCensusNotPinned):
			e.lose("the durable's pinned client was another when the start rule read it")
			settle(censusEndDroppedAtPinCheck)
			return
		case err != nil:
			if errors.Is(err, censusstate.ErrUnsupportedVersion) {
				e.reopen = true
			}
			leave("complete the start rule", err)
			return
		}
		e.pin, e.started = pin, true
		report.Nonce = e.nonce()
		e.observe(ctx, barrierCensusAfterStart, report)
		if gained {
			e.cfg.logger.Info("the census holds the count", slog.String("pin_id", pin),
				slog.Uint64("frontier", e.at.Record.Frontier), slog.Int("awaited", len(e.at.Record.Awaited)), slog.Uint64("uncounted", e.at.Record.Uncounted))
			e.listTick(ctx)
		}
	}

	counts, err := e.cfg.judge(ctx, &e.durables, batch)
	if err != nil {
		leave("judge the eligibility of a batch", err)
		return
	}

	if time.Since(began) > e.cfg.pinnedTTL/3+time.Second {
		switch info, err := e.info(ctx); {
		case err != nil:
			leave("read the census durable for the pin check", err)
			return
		case info.PinnedClientID != pin:
			e.lose("the durable's pinned client was another at the batch's pin check")
			settle(censusEndDroppedAtPinCheck)
			return
		}
	}

	record := e.at.Record
	var (
		held      []bus.CensusMessage
		fresh     []censusCount
		sequences []uint64
	)
	for i, message := range batch {
		if _, awaited := slices.BinarySearch(record.Awaited, message.Sequence); message.Sequence <= record.Frontier && !awaited {
			delete(e.observed, message.Sequence)
			e.acknowledge(message)
			continue
		}
		held, sequences = append(held, message), append(sequences, message.Sequence)
		if _, again := e.observed[message.Sequence]; !again {
			fresh = append(fresh, counts[i])
		}
	}
	if len(held) == 0 {
		e.calm()
		settle(censusEndAcknowledged)
		return
	}

	if !e.holdCounted(ctx) {
		e.started = false
		settle(censusEndLeft)
		return
	}
	e.series.observe(fresh)
	for _, sequence := range sequences {
		e.observed[sequence] = struct{}{}
	}
	report.Nonce = e.nonce()
	e.observe(ctx, barrierCensusBeforeCommit, report)
	end := e.record(ctx, pin, sequences)
	if end == censusEndAcknowledged || end == censusEndRecordedInNewCount {
		report.Nonce = e.nonce()
		e.observe(ctx, barrierCensusAfterCommit, report)
		for _, message := range held {
			delete(e.observed, message.Sequence)
			e.acknowledge(message)
		}
		e.calm()
	}
	settle(end)
}

// censusBatch is fetched in ascending stream sequence, each sequence once: a message a fetch
// handed over twice keeps its later delivery.
func censusBatch(fetched []bus.CensusMessage) []bus.CensusMessage {
	batch := slices.Clone(fetched)
	slices.SortStableFunc(batch, func(a, b bus.CensusMessage) int { return cmp.Compare(a.Sequence, b.Sequence) })
	kept := batch[:0]
	for i, message := range batch {
		if i+1 < len(batch) && batch[i+1].Sequence == message.Sequence {
			continue
		}
		kept = append(kept, message)
	}
	return kept
}

// holdCounted takes owed, which a counted batch keeps until it is recorded and acknowledged or
// the hold of the count ends, and keeps holding it where the engine owes a record already; it
// reports false where the listener stops first: the batch is then not counted.
func (e *censusFrontier) holdCounted(ctx context.Context) bool {
	if e.stopping(ctx) {
		return false
	}
	if e.owes {
		return true
	}
	select {
	case e.owed <- struct{}{}:
		e.owes = true
		return true
	case <-e.stop:
		return false
	case <-ctx.Done():
		return false
	}
}

// settleOwed has the loop hold owed while the engine owes a record, and only then: while it holds
// the count and a message it observed is unrecorded, as after a batch whose commit could not be
// made, or a pin gained again over such a batch. A drain waiting for owed returns once the loop lets
// it go. A drain that holds it already has returned, and the loop takes it no more.
func (e *censusFrontier) settleOwed() {
	owes := e.pin != "" && len(e.observed) > 0
	switch {
	case owes && !e.owes:
		select {
		case e.owed <- struct{}{}:
			e.owes = true
		default:
		}
	case !owes && e.owes:
		<-e.owed
		e.owes = false
	}
}

// recordObserved records, once the loop has stopped (drain), every message the engine observed
// and has not seen recorded: those of a batch whose commit could not be made, which the server
// has not delivered again. It commits their sequences as one batch through record, on the record
// the engine holds, with the read back of a send whose answer was lost and the start rule where
// another writer moved the record, and observes none of them again; their messages stay
// unacknowledged and come again at or below the frontier, counting nothing. A try that could not
// be made is made again after the engine's retry wait, unless a read of the durable's info then
// finds another pinned client. It ends once that record lands, once the engine no longer holds
// the count by that pin rule or at a refused commit's (lose), once the durable is gone (reopen),
// or once ctx ends, which no step of the listener's stop before the drain returns does.
func (e *censusFrontier) recordObserved(ctx context.Context) {
	e.settleOwed()
	if !e.owes {
		return
	}
	for e.owes && !e.reopen && ctx.Err() == nil {
		sequences := slices.Sorted(maps.Keys(e.observed))
		switch e.record(ctx, e.pin, sequences) {
		case censusEndAcknowledged, censusEndRecordedInNewCount:
			for _, sequence := range sequences {
				delete(e.observed, sequence)
			}
			e.calm()
		case censusEndLeft:
			if clock.Real().Sleep(ctx, e.cfg.retryWait) == nil {
				if info, err := e.info(ctx); err == nil && info.PinnedClientID != e.pin {
					e.lose("the durable's pinned client was another while the stopping census recorded what it observed")
				}
			}
		}
		e.settleOwed()
	}
	if len(e.observed) > 0 {
		e.cfg.logger.Warn("the stopping census did not record every message it observed before its hold of the count ended; the next holder counts those messages again",
			slog.Int("messages", len(e.observed)))
	}
}

// acknowledge acknowledges message on the census durable. One the server does not take is
// delivered again once the durable's AckWait has passed, at or below the frontier and on no list,
// so it counts nothing then and is acknowledged again.
func (e *censusFrontier) acknowledge(message bus.CensusMessage) {
	if err := message.Ack(); err != nil {
		e.cfg.logger.Warn("the census could not acknowledge a message it had recorded; the server delivers it again and it counts nothing",
			slog.Uint64("sequence", message.Sequence), slog.String("error", err.Error()))
	}
}

// record commits a batch the engine has counted under pin, whose counted messages are sequences,
// ascending, and answers its end (the censusEnd names): one compare-and-set of the record moves
// the frontier to the batch's highest sequence where that is above it, takes the counted awaited
// sequences off the list and adds the batch's holes to the uncounted total (censusBatchUpdate).
//
// A refused commit sends the engine to the durable's info. Where the pinned client is no longer
// pin, nothing more is counted and the hold is over. Where pin is still pinned, the start rule
// runs again on the record another writer left, and the batch is committed on the record that
// leaves, with no message of it observed again; where the bucket holds no record, that same
// start begins a new count, which records the batch as counted (start). A commit that could not
// be made leaves the batch unacknowledged.
func (e *censusFrontier) record(ctx context.Context, pin string, sequences []uint64) string {
	for range censusCommitRounds {
		at := e.at
		update := censusBatchUpdate(*at.Record, sequences)
		landed, _, err := e.write(ctx, at, false, func(ctx context.Context) (censusstate.FrontierCommit, error) {
			return e.cfg.store.CommitFrontier(ctx, at, update)
		})
		switch {
		case err != nil:
			e.started = false
			e.warn("commit a batch it counted", err)
			return censusEndLeft
		case landed:
			return censusEndAcknowledged
		}
		e.started = false
		switch info, err := e.info(ctx); {
		case err != nil:
			e.warn("read the census durable after a refused commit", err)
			return censusEndLeft
		case info.PinnedClientID != pin:
			e.lose("the durable's pinned client was another after a refused commit")
			return censusEndDroppedAtRefusedCommit
		}
		switch newCount, err := e.start(ctx, pin, sequences[len(sequences)-1], sequences); {
		case errors.Is(err, errCensusNotPinned):
			e.lose("the durable's pinned client was another when the start rule read it after a refused commit")
			return censusEndDroppedAtRefusedCommit
		case err != nil:
			e.warn("complete the start rule after a refused commit", err)
			return censusEndLeft
		case newCount:
			e.started = true
			return censusEndRecordedInNewCount
		}
		e.started = true
	}
	e.started = false
	e.warn("commit a batch it counted", fmt.Errorf("%w: refused %d times while this listener held the pin", errCensusCommitNotLanded, censusCommitRounds))
	return censusEndLeft
}

// censusBatchUpdate is the commit of a counted batch over record: the frontier at the batch's
// highest sequence where that is above it, the awaited list less the batch's sequences, and the
// uncounted total grown by the batch's holes, the sequences between the frontier and that highest
// one which the batch does not hold. sequences are the batch's counted messages, ascending: each
// is above the frontier or on the awaited list, so every message of the batch above the frontier
// is among them.
func censusBatchUpdate(record censusstate.Frontier, sequences []uint64) censusstate.FrontierUpdate {
	update := censusstate.FrontierUpdate{Frontier: record.Frontier, Uncounted: record.Uncounted}
	if highest := sequences[len(sequences)-1]; highest > record.Frontier {
		first, _ := slices.BinarySearch(sequences, record.Frontier+1)
		update.Frontier = highest
		update.Uncounted += highest - record.Frontier - uint64(len(sequences)-first)
	}
	for _, awaited := range record.Awaited {
		if _, counted := slices.BinarySearch(sequences, awaited); !counted {
			update.Awaited = append(update.Awaited, awaited)
		}
	}
	return update
}

// start is the start rule, run under the pin id pin: at each pin gain, before the next count
// after the engine left a batch unacknowledged or a fetch ended with an error, and again after a
// refused commit while pin is still pinned. It reads the record from the bucket's leader and
// makes one commit before any batch is counted, so a former holder's commit is refused from then
// on. through is the highest sequence of the batch in hand, which the durable has delivered
// whatever its info says. counted is nil but after a refused commit, where it is the sequences of
// the batch the engine counted and holds.
//
// Over a record of this stream it commits the start (startOnRecord). Where the bucket holds no
// record, the record was lost, and where it holds a record that names another stream, that is no
// record of this one (ofThisStream): either way it starts a new count (startNewCount), reporting
// newCount true where its own write won. A commit another writer refused sends it around again on
// the record that writer left, at most censusCommitRounds times.
//
// It answers errCensusNotPinned where the durable's pinned client is not pin, and any other
// error where a read failed, the awaited list would pass its bound, or the commit could not be
// made: the record is then as it was, and the caller observes and acknowledges nothing.
func (e *censusFrontier) start(ctx context.Context, pin string, through uint64, counted []uint64) (newCount bool, err error) {
	for range censusCommitRounds {
		read, err := e.readRecord(ctx)
		if err != nil {
			return false, fmt.Errorf("read the census record: %w", err)
		}
		read, stream, _, err := e.ofThisStream(ctx, read)
		if err != nil {
			return false, fmt.Errorf("read the stream's identity: %w", err)
		}
		var landed bool
		if read.Record == nil {
			landed, err = e.startNewCount(ctx, read, stream, pin, through, counted)
		} else {
			landed, err = e.startOnRecord(ctx, read, pin, through)
		}
		switch {
		case err != nil:
			return false, err
		case landed:
			e.forgetRecorded()
			return read.Record == nil, nil
		}
	}
	return false, fmt.Errorf("%w: the start commit was refused %d times", errCensusCommitNotLanded, censusCommitRounds)
}

// forgetRecorded drops from observed each sequence the record the engine holds shows classified,
// at or below its frontier and not awaited: a commit recorded it, another holder's or a new
// count's, or the stream removed it, so it is not delivered to be counted again.
func (e *censusFrontier) forgetRecorded() {
	record := e.at.Record
	for sequence := range e.observed {
		if _, awaited := slices.BinarySearch(record.Awaited, sequence); sequence <= record.Frontier && !awaited {
			delete(e.observed, sequence)
		}
	}
}

// startOnRecord is the start rule over read's record, and reports whether its commit landed.
//
// It first reconciles each recorded awaited sequence against the stream (reconcile); a read that
// proves nothing fails the start with nothing committed. It then reads the durable's info, whose
// pinned client must be pin, and takes d: the info's delivered sequence, or through, the highest
// sequence of the batch in hand, where an info read from a durable's leader that is behind names
// a lower one. It lists the messages the stream still holds in (F, d]: each was delivered and
// not committed, so it is unacknowledged and comes again. Its one commit holds the awaited
// sequences the stream still holds joined with those messages, the frontier at d where d is above
// it, and the uncounted total grown by the awaited sequences the stream removed and by the holes
// in (F, d]. A removed sequence or a hole that this engine observed in a batch it could not
// record is in its histograms already, so the commit records it as counted and adds it to no
// uncounted total (uncountedOf, holesIn); it stays in observed until the commit lands
// (forgetRecorded). The joined list is checked against the record's bound before the commit and
// never cut. The commit is made even where it changes nothing, since it is what refuses a former
// holder's commit.
func (e *censusFrontier) startOnRecord(ctx context.Context, read censusstate.FrontierRead, pin string, through uint64) (bool, error) {
	record := *read.Record
	retained, removed, err := e.reconcile(ctx, record.Awaited)
	if err != nil {
		return false, err
	}
	info, err := e.info(ctx)
	switch {
	case err != nil:
		return false, fmt.Errorf("read the census durable: %w", err)
	case info.PinnedClientID != pin:
		return false, errCensusNotPinned
	}
	update := censusstate.FrontierUpdate{Frontier: record.Frontier, Awaited: retained, Uncounted: record.Uncounted + e.uncountedOf(removed)}
	if delivered := max(info.Delivered, through); delivered > record.Frontier {
		stored, err := e.storedIn(ctx, record.Frontier, delivered, censusstate.MaxAwaited-len(retained))
		if err != nil {
			return false, err
		}
		update.Frontier = delivered
		update.Awaited = append(update.Awaited, stored...)
		update.Uncounted += e.holesIn(record.Frontier, delivered, stored)
	}
	landed, _, err := e.write(ctx, read, false, func(ctx context.Context) (censusstate.FrontierCommit, error) {
		return e.cfg.store.CommitFrontier(ctx, read, update)
	})
	return landed, err
}

// startNewCount starts a new count of stream over read, a read that found no record of stream
// though the stream holds the census durable: the bucket was deleted or created again after a
// record was written, or the record names another stream. It reports whether its write landed;
// the listener whose write lands counts one reset.
//
// The new record's frontier starts at the durable's acknowledgement floor, which is its baseline
// sequence too, with an uncounted total of 0. As at any start, the messages the stream still
// holds between that floor and d, the durable's delivered sequence or through where that is
// higher (startOnRecord), are awaited, except those of counted, a batch this engine counted and
// holds, which the same write records as counted; the sequences of that range the stream no
// longer holds add to the uncounted total, but those this engine observed (holesIn); and the
// frontier is d. The write is fenced where read found the key, revision 0 in a new bucket or the
// revision of the other stream's record, so of two listeners one write lands.
func (e *censusFrontier) startNewCount(ctx context.Context, read censusstate.FrontierRead, stream, pin string, through uint64, counted []uint64) (bool, error) {
	info, err := e.info(ctx)
	switch {
	case err != nil:
		return false, fmt.Errorf("read the census durable: %w", err)
	case info.PinnedClientID != pin:
		return false, errCensusNotPinned
	}
	floor, delivered := info.AckFloor, max(info.Delivered, info.AckFloor, through)
	stored, err := e.storedIn(ctx, floor, delivered, censusstate.MaxAwaited+len(counted))
	if err != nil {
		return false, err
	}
	baseline := censusstate.Baseline{Stream: stream, Sequence: floor, Frontier: delivered, Uncounted: e.holesIn(floor, delivered, stored)}
	for _, sequence := range stored {
		if _, held := slices.BinarySearch(counted, sequence); !held {
			baseline.Awaited = append(baseline.Awaited, sequence)
		}
	}
	if len(baseline.Awaited) > censusstate.MaxAwaited {
		return false, fmt.Errorf("%w: %d between the durable's floor %d and its delivered sequence %d", errCensusAwaitedOverBound, len(baseline.Awaited), floor, delivered)
	}
	landed, current, err := e.write(ctx, read, true, func(ctx context.Context) (censusstate.FrontierCommit, error) {
		return e.cfg.store.StartBaseline(ctx, read, baseline)
	})
	if landed {
		e.countReset(*current.Record)
	}
	return landed, err
}

// countReset counts the new count record started, which this listener's write won after it found
// no record of this stream beside the durable, in envoy_stream_census_resets_total, and logs it.
func (e *censusFrontier) countReset(record censusstate.Frontier) {
	e.series.reset()
	e.cfg.logger.Warn("the census found no record of this stream beside its durable and started a new count; what an earlier record counted is not in it",
		slog.String("stream", record.Stream),
		slog.Uint64("baseline_sequence", record.BaselineSequence),
		slog.Time("baseline_written_at", record.BaselineWrittenAt),
		slog.Uint64("frontier", record.Frontier),
		slog.Int("awaited", len(record.Awaited)),
		slog.Uint64("uncounted", record.Uncounted))
}

// reconcile proves, for each of awaited, the record's awaited sequences in ascending order,
// whether the stream still holds it, with gets of the next stored message at or after a sequence
// (nextStored): a get that answers the sequence itself proves it stored, and one that answers a
// later sequence, or that the stream holds none at or after it, proves it removed, and every
// awaited sequence the get passed with it. It answers the sequences still stored and those
// removed, each ascending. Any other answer of a get proves nothing and fails the reconciliation:
// it answers then, beside the error, what the gets before it proved, which is every awaited
// sequence below the one that get was for.
func (e *censusFrontier) reconcile(ctx context.Context, awaited []uint64) (retained, removed []uint64, err error) {
	// next is the stored sequence the last get answered, and none says a get answered that the
	// stream holds no message at or after its sequence.
	var next uint64
	none := false
	for _, sequence := range awaited {
		if !none && next < sequence {
			next, err = e.nextStored(ctx, sequence)
			switch {
			case errors.Is(err, nats.ErrMsgNotFound):
				none = true
			case err != nil:
				return retained, removed, fmt.Errorf("prove whether the stream still holds the awaited sequence %d: %w", sequence, err)
			}
		}
		if !none && next == sequence {
			retained = append(retained, sequence)
		} else {
			removed = append(removed, sequence)
		}
	}
	return retained, removed, nil
}

// uncountedOf is how many of removed, sequences the stream proved removed, are uncounted: each
// but those this engine observed in a batch it has not seen recorded (observed), which are in its
// histograms already, so the commit that classifies them records them as counted.
func (e *censusFrontier) uncountedOf(removed []uint64) uint64 {
	var uncounted uint64
	for _, sequence := range removed {
		if _, seen := e.observed[sequence]; !seen {
			uncounted++
		}
	}
	return uncounted
}

// holesIn is how many sequences of (after, through] that stored, the ascending sequences the
// stream holds there, leaves out are uncounted: each but those this engine observed in a batch it
// has not seen recorded, as uncountedOf says.
func (e *censusFrontier) holesIn(after, through uint64, stored []uint64) uint64 {
	holes := through - after - uint64(len(stored))
	for sequence := range e.observed {
		if _, held := slices.BinarySearch(stored, sequence); sequence > after && sequence <= through && !held {
			holes--
		}
	}
	return holes
}

// storedIn lists the sequences of the messages the stream holds in (after, through], ascending,
// with one get for each and one more past through or past the stream's end (nextStored). It
// fails where a get proves nothing, and with errCensusAwaitedOverBound once it has listed more
// than bound, the most the caller's awaited list can still take.
func (e *censusFrontier) storedIn(ctx context.Context, after, through uint64, bound int) ([]uint64, error) {
	var stored []uint64
	for cursor := after + 1; cursor <= through; {
		sequence, err := e.nextStored(ctx, cursor)
		switch {
		case errors.Is(err, nats.ErrMsgNotFound):
			return stored, nil
		case err != nil:
			return nil, fmt.Errorf("list the messages the stream holds in (%d, %d]: %w", after, through, err)
		case sequence > through:
			return stored, nil
		}
		if stored = append(stored, sequence); len(stored) > bound {
			return nil, fmt.Errorf("%w: the stream holds more than %d in (%d, %d]", errCensusAwaitedOverBound, bound, after, through)
		}
		cursor = sequence + 1
	}
	return stored, nil
}

// nextStored is the sequence of the first message the stream holds at or after sequence, on any
// subject, which the stream's leader answers (bus.Client.NextStoredMessage); its error wraps
// nats.ErrMsgNotFound where the stream holds none.
func (e *censusFrontier) nextStored(ctx context.Context, sequence uint64) (uint64, error) {
	getCtx, cancel := e.within(ctx)
	defer cancel()
	message, err := e.cfg.client.NextStoredMessage(getCtx, ">", sequence)
	return message.Sequence, err
}

// write makes one commit of the census record, fenced on at, with send, which sends it through
// the store (censusstate.Store.CommitFrontier or StartBaseline); reset says its landing starts a
// new count after a lost record. It reports landed with the record as it stands, which the engine
// holds from then on, or, where another writer's record stands in its way, that record's read.
//
// A send whose answer was lost is read back by its nonce until a read answers (sendCommit). A read
// that finds neither that nonce nor any other change means the send had not landed yet: it can
// still land, at the revision it is fenced on and nowhere else, so the commit is sent again on
// that same fence, where at most one of the sends lands, and a later read that carries the nonce
// of any of them is this commit, landed, and never another writer's. A commit that ends with an
// error leaves its sends outstanding for the engine's later reads to settle (settleOutstanding),
// and its caller acknowledges nothing.
func (e *censusFrontier) write(ctx context.Context, at censusstate.FrontierRead, reset bool, send func(context.Context) (censusstate.FrontierCommit, error)) (landed bool, current censusstate.FrontierRead, err error) {
	// sent is the nonce of each send of this commit that may have reached the bucket. A send the
	// store refused unsent carries no nonce of its own: none, or the nonce of the record it was
	// to write over, which is never taken for this commit's.
	var sent []string
	outstanding := func() {
		for _, nonce := range sent {
			e.outstanding[nonce] = censusCandidate{revision: at.Revision, reset: reset}
		}
	}
	for round := 1; ; round++ {
		commit, err := e.sendCommit(ctx, send)
		if nonce := commit.Record.Nonce; nonce != "" && !commit.Committed && (at.Record == nil || nonce != at.Record.Nonce) {
			sent = append(sent, nonce)
		}
		switch {
		case err != nil:
			outstanding()
			return false, censusstate.FrontierRead{}, err
		case commit.Committed:
			e.at = censusstate.FrontierRead{Epoch: at.Epoch, Revision: commit.Revision, Record: &commit.Record}
			return true, e.at, nil
		}
		current := commit.Current
		if current.Record != nil && slices.Contains(sent, current.Record.Nonce) {
			e.at = current
			return true, current, nil
		}
		e.settleOutstanding(current)
		if current.Epoch != at.Epoch || current.Revision != at.Revision {
			return false, current, nil
		}
		if round == censusCommitRounds {
			outstanding()
			return false, censusstate.FrontierRead{}, fmt.Errorf("%w: sent %d times, each answer lost, and the record is as it was", errCensusCommitNotLanded, round)
		}
		if err := clock.Real().Sleep(ctx, censusResendWait); err != nil {
			outstanding()
			return false, censusstate.FrontierRead{}, err
		}
	}
}

// sendCommit sends one commit within the engine's request wait and, where its answer was lost
// and the read that would say whether it landed did not answer (censusstate.ErrUnresolved), reads
// the record back by the candidate's nonce, after a pause each, until a read answers or
// censusCommitRounds reads have not.
func (e *censusFrontier) sendCommit(ctx context.Context, send func(context.Context) (censusstate.FrontierCommit, error)) (censusstate.FrontierCommit, error) {
	sendCtx, cancel := e.within(ctx)
	commit, err := send(sendCtx)
	cancel()
	for round := 0; errors.Is(err, censusstate.ErrUnresolved) && round < censusCommitRounds; round++ {
		if clock.Real().Sleep(ctx, e.cfg.retryWait) != nil {
			break
		}
		resolveCtx, cancel := e.within(ctx)
		commit, err = e.cfg.store.ResolveFrontier(resolveCtx, commit.Record)
		cancel()
	}
	return commit, err
}

// settleOutstanding settles the commits of this engine that could still land against read, a
// read of the record from the bucket's leader: one whose nonce the record carries has landed,
// and counts its reset where it started a new count; one fenced on a revision the key has left
// can no longer land. The rest stay.
func (e *censusFrontier) settleOutstanding(read censusstate.FrontierRead) {
	for nonce, candidate := range e.outstanding {
		switch {
		case read.Record != nil && read.Record.Nonce == nonce:
			delete(e.outstanding, nonce)
			if candidate.reset {
				e.countReset(*read.Record)
			}
		case read.Revision != candidate.revision:
			delete(e.outstanding, nonce)
		}
	}
}
