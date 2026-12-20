package census

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
)

var errFenced = errors.New("census clock ownership changed")

var errRecordBound = errors.New("the census keeps its bound of state records")

type storage interface {
	readClock(context.Context) (clockEntry, error)
	writeClock(context.Context, uint64, clockRecord) (clockEntry, error)
	load(context.Context) (map[string]storedMark, error)
	put(context.Context, uint64, string, absenceRecord) error
	maxAge() time.Duration
}

type continuity struct {
	Sessions, Known uint64
	CaughtUp        bool
}

type source interface {
	observe(context.Context) (continuity, error)
	visit(yield func(sessionID string, registration session.Registration, knownWritten time.Time))
	writesSince(start int64, machine func(string)) (olderBuild bool)
	liveWindow() time.Duration
}

type report struct {
	until            time.Time
	absent, known    int
	capture, start   int64
	observed, paused uint64
	complete         bool
	seen             uint8
	unexpected       bool
	cause            cause
}

// Config is what a deployment sets for the census.
type Config struct {
	// Enabled turns the census's writes on.
	Enabled bool
	// Machines are the registering listeners' machine ids the window may see, at most eight. A
	// registration through any other keeps the window's capture incomplete.
	Machines []string
}

// Option changes a producer for a test.
type Option func(*Producer)

// WithTick sets the lease's tick in place of Tick, for a test that cannot wait out 20 seconds a
// step. No deployment sets it.
func WithTick(tick time.Duration) Option {
	return func(p *Producer) { p.tick = tick }
}

// MaxStateRecords allows the ten-times known-session population twice over: census rows can
// outlive their known-session records by one bucket retention interval.
const MaxStateRecords = 708_260

// WithRecordBound sets the most state records the producer keeps, in place of MaxStateRecords,
// for a test. No deployment sets it.
func WithRecordBound(bound int) Option {
	return func(p *Producer) { p.bound = bound }
}

// Producer runs the absence census. Every listener runs one; the holder of the clock lease
// computes and exports the aggregate.
type Producer struct {
	config  Config
	tick    time.Duration
	owner   string
	store   storage
	source  source
	log     *slog.Logger
	refused *metrics.Counter
	// bound is the most state records kept (MaxStateRecords); boundRefused counts each record
	// refused past it.
	bound        int
	boundRefused *metrics.Counter
	published    atomic.Pointer[report]

	clock           clockEntry
	seenRevision    uint64
	unchangedSince  time.Time
	lastWrite       time.Time
	lastObservation continuity
	settled         bool
	failing         bool
	seen            uint8
	unexpected      bool
	// restart is the cause of the window start the next clock write makes, set once the owner
	// found a reason to start the window again.
	restart *cause
	// attempted is a clock write whose outcome is unknown: it may or may not have landed.
	attempted  *clockRecord
	population *population
	written    map[string]storedMark
}

// New registers the census metrics. A disabled producer stores nothing and exports no aggregate.
func New(met *metrics.Registry, log *slog.Logger, config Config, options ...Option) *Producer {
	p := &Producer{config: config, tick: Tick, bound: MaxStateRecords, owner: id.New(), log: log}
	for _, option := range options {
		option(p)
	}
	p.registerMetrics(met)
	return p
}

// step is one turn of the clock lease. Callback delivery order does not affect the current
// decoded registrations or the aging pass over the known population.
func (p *Producer) step(ctx context.Context) {
	now := time.Now()
	observation, err := p.source.observe(ctx)
	if err != nil {
		observation.CaughtUp = false
	}
	current, err := p.store.readClock(ctx)
	if err != nil {
		p.failed("read the census clock", err, false)
		return
	}
	read := time.Now()
	owns := current.Record.Version != 0 && current.Record.Owner == p.owner
	replaced := false
	if p.clock.Revision != 0 {
		switch {
		case current.Revision == p.clock.Revision && current.Record == p.clock.Record:
		case p.attempted != nil && current.Record == *p.attempted:
			// The write whose answer was lost landed.
			p.clock = current
		case owns || (p.attempted == nil && read.Sub(p.lastWrite) < (takeoverTicks-1)*p.tick):
			// The owner reads a clock that is neither its last confirmed write nor the one it
			// attempted. In its own name, or in another's before any contender could have waited
			// out the lease, it came from outside the lease: a writer hold or a restore of the
			// bucket put an earlier clock, and earlier records, back. The tick short of the lease
			// keeps a contender whose clock runs a little fast from reading as a restore. After a
			// write of unknown outcome another owner may have won the clock lawfully, so only a
			// clock in this owner's name counts then.
			replaced = true
			p.startAgain(causeClockReplaced)
		}
	}
	p.attempted = nil
	leased := owns || replaced
	fresh := current.Record.Version == 0 || (leased && p.restart != nil)
	if !leased {
		p.drop()
		if current.Revision != p.seenRevision || p.unchangedSince.IsZero() {
			p.seenRevision, p.unchangedSince = current.Revision, now
		}
		if !observation.CaughtUp || (!fresh && now.Sub(p.unchangedSince) < takeoverTicks*p.tick) {
			return
		}
	}
	continuous := owns && p.clock.Revision == current.Revision && p.settled && observation.CaughtUp && observation == p.lastObservation
	next := clockRecord{Version: 1, Owner: p.owner}
	if fresh {
		if p.restart != nil {
			next.Cause = *p.restart
		}
	} else {
		next = current.next(p.owner, now.Sub(p.lastWrite), continuous, p.seen, p.unexpected)
	}
	p.settled = false
	written, err := p.store.writeClock(ctx, current.Revision, next)
	if errors.Is(err, errFenced) {
		// Another writer won the clock between this read and this write, so this producer no
		// longer holds the lease it would measure a replaced clock against.
		p.lastWrite = time.Time{}
		p.drop()
		return
	}
	if err != nil {
		p.attempted = &next
		p.failed("write the census clock", err, true)
		return
	}
	landed := time.Now()
	p.clock, p.lastWrite, p.lastObservation = written, now, observation
	p.seen, p.unexpected = written.Record.Seen, written.Record.Unexpected
	observed, paused, start := written.totals()
	if fresh || !owns || p.population == nil {
		p.restart = nil
		// The state is read once the watcher has applied what the bucket held after this clock
		// write, so a deposed owner's last fenced writes are in it.
		settledView, err := p.source.observe(ctx)
		if err != nil || !settledView.CaughtUp {
			p.population = nil
			p.failed("read the census state", errors.New("the known-session copy is not following and caught up"), false)
			return
		}
		marks, err := p.store.load(ctx)
		if err != nil {
			p.population = nil
			p.failed("read the census state", err, false)
			return
		}
		p.written = marks
		restored := make(map[string]absenceRecord, len(marks))
		for key, mark := range marks {
			restored[key] = mark.Record
		}
		p.population = newPopulation(start, restored, !fresh)
	}
	if !observation.CaughtUp {
		p.failed("observe the session and known-session caches", errors.New("a copy is not following and caught up"), false)
		return
	}
	desired, absent, known := p.population.reconcile(observed, uint64(p.source.liveWindow()), p.source.visit)
	olderBuild := p.source.writesSince(start, func(machine string) {
		if at := slices.Index(p.config.Machines, machine); at >= 0 && at < 8 {
			p.seen |= 1 << at
		} else {
			p.unexpected = true
		}
	})
	if olderBuild {
		p.startAgain(causeOlderBuild)
		return
	}
	if p.seen != written.Record.Seen || p.unexpected != written.Record.Unexpected {
		// State records carry no machine facts. Persist the facts before the state writes, so
		// a takeover after those writes cannot lose a session that has already stopped.
		next := written.next(p.owner, 0, false, p.seen, p.unexpected)
		began := time.Now()
		persisted, err := p.store.writeClock(ctx, written.Revision, next)
		if errors.Is(err, errFenced) {
			p.lastWrite = time.Time{}
			p.drop()
			return
		}
		if err != nil {
			p.attempted = &next
			p.failed("store census machine facts", err, true)
			return
		}
		written, landed = persisted, time.Now()
		p.clock, p.lastWrite, p.lastObservation = written, began, observation
		observed, paused, start = written.totals()
	}
	settled, owned := p.settle(ctx, written, desired)
	if !owned {
		p.drop()
		return
	}
	// A write can take long enough for a contender to acquire the clock. Read the fence once
	// more before publishing.
	confirmed, err := p.store.readClock(ctx)
	if err != nil || confirmed.Revision != written.Revision || confirmed.Record.Owner != p.owner {
		p.drop()
		return
	}
	p.settled = settled
	if !settled {
		return
	}
	candidate := report{until: landed.Add(p.tick), absent: absent, known: known,
		capture: written.Stored.UnixNano(), start: start, observed: observed, paused: paused,
		seen: p.seen, unexpected: p.unexpected, cause: written.Record.Cause,
		complete: observed >= uint64(Window) && !p.unexpected}
	if p.failing {
		p.failing = false
		p.log.Info("absence census settled again")
	}
	p.published.Store(&candidate)
}

// startAgain has the next clock write start the window again, for why.
func (p *Producer) startAgain(why cause) {
	if p.restart == nil {
		p.log.Warn("absence census starts its window again", slog.String("cause", why.String()))
	}
	p.restart = &why
	p.settled = false
	p.incomplete()
}

// settle writes each state record desired holds that the bucket does not hold as it is, and
// writes again one written half the bucket's age ago, every write conditional on the clock
// revision written. No record is ever deleted: the bucket's age removes one no owner keeps.
// owned is false once a write found the clock moved.
func (p *Producer) settle(ctx context.Context, clock clockEntry, desired map[string]absenceRecord) (settled, owned bool) {
	age := p.store.maxAge()
	refresh := age / 2
	for key, mark := range p.written {
		if mark.Attempt != 0 && mark.Attempt != clock.Revision {
			mark.KeepSince, mark.Attempt = clock.Stored, 0
			p.written[key] = mark
		}
		retained := mark.KeepSince
		if retained.IsZero() {
			retained = mark.Written
		}
		if age > 0 && mark.Attempt == 0 && clock.Stored.Sub(retained) >= age {
			delete(p.written, key)
		}
	}
	settled = true
	for key, record := range desired {
		old, found := p.written[key]
		if found && !old.Unconfirmed && old.Record == record && (refresh <= 0 || clock.Stored.Sub(old.Written) < refresh) {
			continue
		}
		if !found && len(p.written) >= p.bound {
			// Refused before any write, so the census never takes room the bucket's other writers
			// need. The session it would record is not counted, so the pass stays unsettled and
			// the capture incomplete.
			p.boundRefused.Inc()
			p.failed("store a state record past the census's bound", errRecordBound, false)
			settled = false
			continue
		}
		if err := ctx.Err(); err != nil {
			// A write the pass never sends stores nothing, so it reserves no room.
			p.failed("write census state", err, true)
			return false, true
		}
		// Charge the key before sending: even an error can mean the bucket stored it. An
		// uncertain value keeps its slot until a later clock fences it and its whole age passes.
		prior := old
		old.Attempt, old.Unconfirmed = clock.Revision, true
		p.written[key] = old
		if err := p.store.put(ctx, clock.Revision, key, record); err != nil {
			if errors.Is(err, errFenced) {
				return false, false
			}
			if errors.Is(err, errStoreBound) {
				// The stream refused the write, so it stored nothing.
				if found {
					p.written[key] = prior
				} else {
					delete(p.written, key)
				}
			}
			p.failed("write census state", err, true)
			settled = false
			continue
		}
		old.Record, old.Written, old.Unconfirmed = record, clock.Stored, false
		p.written[key] = old
	}
	return settled, true
}

func (p *Producer) drop() {
	p.settled = false
	p.population = nil
	p.restart = nil
	p.seen, p.unexpected = 0, false
	p.published.Store(nil)
}

// failed counts only store-bound refusals; every failed write still pauses the clock.
func (p *Producer) failed(what string, err error, write bool) {
	p.settled = false
	if write && errors.Is(err, errStoreBound) {
		p.refused.Inc()
	}
	if !p.failing {
		p.failing = true
		p.log.Warn("absence census paused: could not "+what, slog.String("error", err.Error()))
	}
	p.incomplete()
}

func (p *Producer) incomplete() {
	if old := p.published.Load(); old != nil {
		next := *old
		next.complete = false
		p.published.Store(&next)
	}
}

// Run steps the census until ctx ends, storing it under the census keys of the known-session
// bucket. A disabled producer returns at once.
func (p *Producer) Run(ctx context.Context, sessions *session.SessionRegistry, known *session.KnownSessions) {
	if !p.config.Enabled {
		return
	}
	p.store = &knownBucketStore{bucket: known.Bucket, rows: known.EachCensusRow}
	listener := newListenerSource(sessions, known, p.config.Machines)
	defer listener.stop()
	p.source = listener
	ticker := time.NewTicker(stepEvery(p.tick))
	defer ticker.Stop()
	defer p.drop()
	for {
		stepCtx, cancel := context.WithTimeout(ctx, p.tick)
		p.step(stepCtx)
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
