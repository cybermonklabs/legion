package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
)

const (
	expiryWalkBatch     = 256
	expiryWalkReadAhead = bus.StoredReadsAtOnce
	expiryFrontPatience = 2 * time.Minute

	expiryDeletedListed = 1 << 16
)

// The walk starts no message after expiryWalkTime, which is 30,000 numbers in a cycle at the pace of the reads by
// number. A call that it has begun ends within expiryWalkCalls, and expiryWalkBudget leaves the records of the running
// sessions the last 5 s and more. All of it ends 20 s before the presence observer's next cycle.
const (
	expiryWalkTime   = 30 * time.Second
	expiryWalkCalls  = expiryWalkTime + 5*time.Second
	expiryWalkBudget = expiryWalkCalls + 5*time.Second
)

// expiryPositionReadsAtOnce is how many sessions' positions are read side by side. While a session has a consumer, the
// consumer's leader answers from its queue of status requests, with the workers that also answer the reads by number and
// only once none of those waits. The walk starts no read by number while it waits for positions, so once its reads ahead
// are answered it holds four of a server's five workers at most. Reads by number of registrations can come on top.
const expiryPositionReadsAtOnce = 4

func (m *sessionRelays) answeredExpiry(sessionID, streamID string) func(message session.ExpiryCandidate) bool {
	return m.settledExpiry(sessionID, streamID, 0)
}

// settledExpiry is answeredExpiry for a judgement of a stream whose first message is at first. What the listener took
// elsewhere counts only once it has left the stream: until then it comes again where its acknowledgement was lost. A
// message that a relay here waits for now stays unsettled, also once that relay has ended. So does one that the
// session's record marks as shown at a later delivery than the one that was withheld or taken.
func (m *sessionRelays) settledExpiry(sessionID, streamID string, first uint64) func(message session.ExpiryCandidate) bool {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	answered := []seqRanges{slices.Clone(m.leftAnswers[sessionID][streamID])}
	var withheld, taken []seqRanges
	for _, stop := range m.stops[sessionID] {
		for _, ranges := range stop.answered[streamID] {
			answered = append(answered, slices.Clone(ranges))
		}
	}
	for record := range m.records {
		if done := record.done[streamID]; record.sessionID == sessionID && done != nil {
			answered = append(answered, slices.Clone(done.answered))
			withheld, taken = append(withheld, slices.Clone(done.withheld)), append(taken, slices.Clone(done.taken))
		}
	}
	var waiting []func(sequence uint64) bool
	unshown := map[uint64]session.ExpiryDelivery{}
	for record := range m.expiryRecordsLocked(sessionID, streamID) {
		waiting = append(waiting, record.expiry.progress.Waiting())
		maps.Copy(unshown, record.expiry.unshown)
	}
	return func(message session.ExpiryCandidate) bool {
		holds := func(done seqRanges) bool { return done.contains(message.Sequence) }
		if slices.ContainsFunc(answered, holds) {
			return true
		}
		if !slices.ContainsFunc(withheld, holds) && (message.Sequence >= first || !slices.ContainsFunc(taken, holds)) {
			return false
		}
		return !message.ShownAfter(unshown[message.Sequence]) &&
			!slices.ContainsFunc(waiting, func(waits func(uint64) bool) bool { return waits(message.Sequence) }) &&
			!m.expiryWaits(sessionID, session.ExpiryKey{StreamID: streamID, Sequence: message.Sequence})
	}
}

func sideBySide(count int, work func(i int)) {
	for first := 0; first < count; first += expiryPositionReadsAtOnce {
		var wg sync.WaitGroup
		for i := first; i < min(count, first+expiryPositionReadsAtOnce); i++ {
			wg.Go(func() { work(i) })
		}
		wg.Wait()
	}
}

const expiryWalkBehindLine = "the expiry walk is behind: the oldest message it has not passed is within a sixth of the stream's max_age of its end, and if it ends first the walk knows of no session that is owed it"

const expiryUnloadableLine = "the server holds a message that it cannot load, and does not remove by its age either: once the message is the stream's first one, the front stands still and mail that expires can go untold for every session, until another server with a good copy leads the stream or a purge goes through the message"

var expiryWalkLease = listenerPresenceInterval + expiryWalkBudget

var (
	errExpiryCopyBehind   = errors.New("the listener's copy of the known-session records is behind their bucket")
	errExpiryReadUnproven = errors.New("the stream did not answer for a message that it can still hold")
	errExpiryUnreadable   = errors.New("the server holds a message that it cannot load")
	errExpiryPlaceRefused = errors.New("the server refuses this listener the positions of sessions, so the walk waits here for another listener")
	errExpiryStreamMoved  = errors.New("the notification stream changed during the expiry walk")
)

type expiryFloorRead struct {
	floor uint64
	order uint64
}

// expiryPlaces keeps how far each stopped session has read, one with neither a registration nor a consumer, so that the
// walk asks the server once and not for each message that the session is owed. The place moves only when the session has
// come back and stopped again.
type expiryPlaces struct {
	mu       sync.Mutex
	streamID string
	held     map[string]expiryPlace
}

type expiryPlace struct {
	floor uint64
	seen  expirySeen
}

// expirySeen differs once a session has come back. Each write and each delete of its registration moves revision, which
// the listener's copy of the bucket also keeps of a delete. It lets go of a delete only once that has aged out of the
// bucket, and by then the next registration writes lastSeen anew on the session's known-session record.
type expirySeen struct {
	revision uint64
	lastSeen int64
}

func (p *expiryPlaces) begin(streamID string, known func(sessionID string) bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.held == nil || p.streamID != streamID {
		p.streamID, p.held = streamID, map[string]expiryPlace{}
	}
	maps.DeleteFunc(p.held, func(sessionID string, _ expiryPlace) bool { return !known(sessionID) })
}

func (p *expiryPlaces) of(sessionID string, seen expirySeen) (floor uint64, kept bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	place, kept := p.held[sessionID]
	return place.floor, kept && place.seen == seen
}

func (p *expiryPlaces) keep(sessionID string, place expiryPlace) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.held != nil {
		p.held[sessionID] = place
	}
}

func (m *sessionRelays) readExpiryPlace(ctx context.Context, sessionID string) (uint64, error) {
	_, revision, err := m.sessions.GetRevision(sessionID)
	stopped := errors.Is(err, nats.ErrKeyNotFound)
	record, _ := m.cfg.known.Get(sessionID)
	seen := expirySeen{revision: revision, lastSeen: record.LastSeen}
	if stopped {
		if floor, kept := m.expiry.places.of(sessionID, seen); kept {
			return floor, nil
		}
	}
	read, err := m.cfg.client.SessionReadFloorInTurn(ctx, sessionID)
	if err == nil && stopped && !read.Consumer {
		m.expiry.places.keep(sessionID, expiryPlace{floor: read.Floor, seen: seen})
	}
	return read.Floor, err
}

type expiryWalker struct {
	revision   uint64
	stopped    session.ExpiryKey
	floors     map[string]expiryFloorRead
	places     expiryPlaces
	order      atomic.Uint64
	behind     bool
	oldest     atomic.Int64
	overdue    atomic.Int64
	front      session.ExpiryKey
	deleted    []uint64
	deletedOf  string
	unloadable []session.ExpiryKey
	unlisted   bool
	maxAge     atomic.Int64
	marks      atomic.Pointer[[2]expiryMark]
}

type expiryTerm struct {
	owned   bool
	binding uint64
}

func (term expiryTerm) current(m *sessionRelays) bool {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	return term.owned && m.owned.Load() && term.binding == m.receiptBinding
}

type expiryCycle struct {
	now       time.Time
	until     time.Time
	term      expiryTerm
	stream    bus.ExpiryStreamState
	walk      session.ExpiryWalk
	savedFrom uint64
	next      bus.StoredMessage
	nextOrder uint64
	read      bool
	listed    bool
	walks     bool
}

func (c *expiryCycle) due() bool {
	old := c.next.Time.Add(c.stream.MaxAge / 3 * 2)
	return c.next.Sequence != 0 && !old.After(c.now) && !old.After(c.stream.At)
}

// behind reports whether a message that is due, or a number that nobody has read, is next.
func (c *expiryCycle) behind() bool {
	return !c.read || c.due()
}

func (c *expiryCycle) spent(m *sessionRelays) bool {
	return !c.term.current(m) || !m.clk().Now().Before(c.until)
}

func (m *sessionRelays) newExpiryCycle(now time.Time) *expiryCycle {
	m.framesMu.Lock()
	term := expiryTerm{owned: m.owned.Load(), binding: m.receiptBinding}
	m.framesMu.Unlock()
	return &expiryCycle{now: now, until: m.clk().Now().Add(expiryWalkTime), term: term}
}

func (c *expiryCycle) take(read expiryRead) error {
	if read.err != nil {
		return read.err
	}
	c.next, c.nextOrder, c.read = read.stored, read.order, true
	return nil
}

func (m *sessionRelays) walkExpiry(ctx context.Context, now time.Time) error {
	if selectedControl == "pruned" {
		return m.walkExpiryControlPruned(ctx, now)
	}
	c := m.newExpiryCycle(now)
	m.cfg.client.ResumeStoredReads()
	known := m.cfg.known
	// A walk without the right to read the sessions' consumers counts mail that a session has read as unread.
	if known == nil || m.delivery.configuredNoGrant() {
		return nil
	}
	m.pruneLeftAnswers()
	ctx, cancel := clock.WithShownTimeout(m.clk(), ctx, expiryWalkBudget)
	defer cancel()
	m.oweLate(ctx)
	place, walkErr := m.moveExpiryPlace(ctx, c)
	if place.StreamID == "" {
		place, _ = known.CachedExpiryWalk()
	}
	if place.StreamID == "" {
		return walkErr
	}
	return errors.Join(walkErr, m.reconcileRunning(ctx, place.StreamID, c.stream, c.term))
}

func (m *sessionRelays) moveExpiryPlace(ctx context.Context, c *expiryCycle) (place session.ExpiryWalk, err error) {
	calls, cancel := clock.WithShownTimeout(m.clk(), ctx, expiryWalkCalls)
	defer cancel()
	leads, err := m.leadExpiryWalk(calls, c)
	if m.expiry.stopped != (session.ExpiryKey{StreamID: c.walk.StreamID, Sequence: c.walk.Through}) {
		m.expiry.floors = nil
	}
	m.expiry.places.begin(c.walk.StreamID, func(sessionID string) bool {
		_, known := m.cfg.known.Get(sessionID)
		return known
	})
	if err == nil && leads {
		err = m.passExpiryMessages(ctx, calls, c)
	}
	switch {
	case c.read:
		m.noteExpiryAge(c)
	case c.stream.StreamID != "":
		m.expiry.oldest.Store(time.UnixMilli(cmp.Or(c.walk.PassedAt, c.walk.KnownFromMovedAt)).UnixNano())
	}
	if c.stream.StreamID != "" {
		m.noteExpiryDeletions(c.stream)
		m.noteExpiryLast(c.stream, c.now)
		m.noteExpiryFront(c.stream)
	}
	return c.walk, err
}

func (m *sessionRelays) leadExpiryWalk(ctx context.Context, c *expiryCycle) (bool, error) {
	for {
		held, revision, found, err := m.cfg.known.ReadExpiryWalk(ctx)
		if err != nil {
			return false, err
		}
		c.walk = held
		if c.stream, err = m.cfg.client.ExpiryStream(ctx); err != nil {
			return false, err
		}
		c.walk = placeExpiryWalk(held, found, c.stream, c.now)
		placed := found && held.StreamID == c.walk.StreamID
		c.savedFrom = c.walk.KnownFrom
		if placed {
			c.savedFrom = held.KnownFrom
		}
		owned := found && revision == m.expiry.revision
		c.walks = c.term.current(m) && (!placed || owned || c.stream.At.Sub(time.UnixMilli(held.StoredAt)).Abs() >= expiryWalkLease)
		if err := m.readBehindExpiry(ctx, c); err != nil || !c.walks {
			return false, err
		}
		if found && c.walk == held && (owned || !c.behind()) {
			return c.behind(), nil
		}
		stored, err := m.saveExpiryWalk(ctx, c, revision)
		if err != nil {
			return false, err
		}
		if !stored {
			continue
		}
		return c.behind(), nil
	}
}

func (m *sessionRelays) saveExpiryWalk(ctx context.Context, c *expiryCycle, revision uint64) (bool, error) {
	c.walk.StoredAt = c.stream.At.UnixMilli()
	written, stored, err := m.cfg.known.WriteExpiryWalk(ctx, c.walk, revision)
	if !stored {
		return false, err
	}
	m.expiry.revision = written
	if c.walk.KnownFrom != c.savedFrom {
		m.logger.Warn("messages can have left the stream before the expiry walk read them; a session whose position is before known_from is judged by the stream's first sequence instead",
			slog.String("stream_id", c.walk.StreamID), slog.Uint64("old_known_from", c.savedFrom),
			slog.Uint64("known_from", c.walk.KnownFrom))
		c.savedFrom = c.walk.KnownFrom
	}
	return true, nil
}

func (m *sessionRelays) readBehindExpiry(ctx context.Context, c *expiryCycle) error {
	c.next, c.nextOrder, c.read = bus.StoredMessage{}, 0, c.stream.MaxAge <= 0 || c.walk.Through >= c.stream.Last
	if c.read {
		return nil
	}
	if err := c.take(m.readExpiryAt(ctx, c.walk.Through+1, m.expiry.order.Add(1))); !errors.Is(err, nats.ErrMsgNotFound) {
		return err
	}
	return nil
}

func (m *sessionRelays) readExpiryFront(ctx context.Context, c *expiryCycle) error {
	stream, err := m.cfg.client.ExpiryStream(ctx)
	if err != nil {
		return err
	}
	if stream.StreamID != c.walk.StreamID {
		return errExpiryStreamMoved
	}
	c.stream, c.walk = stream, placeExpiryWalk(c.walk, true, stream, c.now)
	return nil
}

// nextExpiry reads from the place to the next message that the stream holds, or through one batch of numbers that hold
// none, and moves the place over the numbers that are gone.
func (m *sessionRelays) nextExpiry(ctx context.Context, c *expiryCycle, ahead *expiryReadAhead) error {
	if c.spent(m) {
		return nil
	}
	if c.walk.Through >= c.stream.Last {
		c.read = true
		return nil
	}
	ahead.last = c.stream.Last
	missed := c.walk.Through
	read := ahead.next(ctx, missed)
	for errors.Is(read.err, nats.ErrMsgNotFound) {
		missed = read.asked
		if missed == c.stream.Last || missed-c.walk.Through == expiryWalkBatch || c.spent(m) {
			break
		}
		read = ahead.next(ctx, missed)
	}
	if !c.term.current(m) {
		return nil
	}
	if read.err != nil && !errors.Is(read.err, nats.ErrMsgNotFound) {
		return read.err
	}
	if missed > c.walk.Through {
		held, err := m.passGoneExpiry(ctx, c, missed)
		if err != nil {
			return err
		}
		if held.asked != 0 {
			read = held
		}
	}
	if read.asked != c.walk.Through+1 {
		return nil
	}
	return c.take(read)
}

// passGoneExpiry moves the place over the numbers through last that are gone, after the server has answered each of
// them with no message. It gives that answer for a message that it cannot load too, and for any message while it loses
// its lead of the stream. So a number is gone only if the stream's first sequence is past it or the stream's list of
// deleted numbers has it. The first number with neither proof is read again: held is that read if it answers, and a
// second miss of a message that the stream still counts is one that the server cannot load.
func (m *sessionRelays) passGoneExpiry(ctx context.Context, c *expiryCycle, last uint64) (held expiryRead, err error) {
	if m.firstUndeletedExpiry(c, last) == 0 {
		c.walk.Through = last
		return expiryRead{}, nil
	}
	if err := m.readExpiryFront(ctx, c); err != nil || c.walk.Through >= last {
		return expiryRead{}, err
	}
	if c.stream.Deleted > expiryDeletedListed {
		c.walk.Through = last
		return expiryRead{}, nil
	}
	sequence, counted := m.firstUndeletedExpiry(c, last), c.stream.Deleted == 0
	if sequence != 0 && !counted && !c.listed {
		if err := m.listDeletedExpiry(ctx, c); err != nil {
			return expiryRead{}, err
		}
		sequence, counted = m.firstUndeletedExpiry(c, last), true
	}
	if sequence == 0 {
		c.walk.Through = last
		return expiryRead{}, nil
	}
	c.walk.Through = sequence - 1
	again := m.readExpiryAt(ctx, sequence, m.expiry.order.Add(1))
	if !errors.Is(again.err, nats.ErrMsgNotFound) {
		return again, nil
	}
	if err := m.readExpiryFront(ctx, c); err != nil || c.walk.Through >= sequence {
		return expiryRead{}, err
	}
	if !counted {
		return expiryRead{}, fmt.Errorf("%w: %d", errExpiryReadUnproven, sequence)
	}
	m.reportUnloadableExpiry(session.ExpiryKey{StreamID: c.walk.StreamID, Sequence: sequence})
	return expiryRead{}, fmt.Errorf("%w: %d", errExpiryUnreadable, sequence)
}

func (m *sessionRelays) reportUnloadableExpiry(message session.ExpiryKey) {
	if slices.Contains(m.expiry.unloadable, message) {
		return
	}
	m.expiry.unloadable = append(m.expiry.unloadable, message)
	m.logger.Error(expiryUnloadableLine,
		slog.String("stream_id", message.StreamID), slog.Uint64("stream_seq", message.Sequence))
}

func (m *sessionRelays) noteExpiryFront(stream bus.ExpiryStreamState) {
	m.expiry.unloadable = slices.DeleteFunc(m.expiry.unloadable, func(message session.ExpiryKey) bool {
		return message.StreamID != stream.StreamID || message.Sequence < stream.First
	})
	if stream.Messages == 0 || stream.MaxAge <= 0 || stream.At.Sub(stream.FirstTime) <= stream.MaxAge {
		m.expiry.front = session.ExpiryKey{}
		m.expiry.overdue.Store(0)
		return
	}
	if front := (session.ExpiryKey{StreamID: stream.StreamID, Sequence: stream.First}); front != m.expiry.front {
		m.expiry.front = front
		m.expiry.overdue.Store(m.clk().Now().UnixNano())
	}
	if stream.FirstTime.Unix() <= 0 || m.expiryFrontOverdueSeconds() > expiryFrontPatience.Seconds() {
		m.reportUnloadableExpiry(m.expiry.front)
	}
}

// firstUndeletedExpiry is the first number from the place through last that the newest list of deleted ones lacks, or 0.
func (m *sessionRelays) firstUndeletedExpiry(c *expiryCycle, last uint64) uint64 {
	if m.expiry.deletedOf != c.walk.StreamID {
		m.expiry.deleted, m.expiry.deletedOf = nil, c.walk.StreamID
	}
	for sequence := c.walk.Through + 1; sequence <= last; sequence++ {
		if _, deleted := slices.BinarySearch(m.expiry.deleted, sequence); !deleted {
			return sequence
		}
	}
	return 0
}

func (m *sessionRelays) listDeletedExpiry(ctx context.Context, c *expiryCycle) error {
	streamID, deleted, err := m.cfg.client.DeletedSequences(ctx)
	if err != nil {
		return err
	}
	if streamID != c.walk.StreamID {
		return errExpiryStreamMoved
	}
	m.expiry.deleted, c.listed = deleted, true
	return nil
}

type expiryRead struct {
	asked  uint64
	order  uint64
	stored bus.StoredMessage
	err    error
}

func (m *sessionRelays) readExpiryAt(ctx context.Context, sequence, order uint64) expiryRead {
	stored, err := m.cfg.client.StoredMessageAtInTurn(ctx, sequence)
	return expiryRead{asked: sequence, order: order, stored: stored, err: err}
}

type expiryReadStarted struct {
	asked  uint64
	answer <-chan expiryRead
}

type expiryReadAhead struct {
	relays *sessionRelays
	last   uint64
	asked  uint64
	queue  [expiryWalkReadAhead]expiryReadStarted
	head   int
	count  int
	wg     sync.WaitGroup
}

func (r *expiryReadAhead) start(ctx context.Context, sequence uint64) {
	answer := make(chan expiryRead, 1)
	r.queue[(r.head+r.count)%len(r.queue)] = expiryReadStarted{asked: sequence, answer: answer}
	r.count++
	order := r.relays.expiry.order.Add(1)
	r.wg.Go(func() { answer <- r.relays.readExpiryAt(ctx, sequence, order) })
}

func (r *expiryReadAhead) take() <-chan expiryRead {
	answer := r.queue[r.head].answer
	r.head, r.count = (r.head+1)%len(r.queue), r.count-1
	return answer
}

func (r *expiryReadAhead) refill(ctx context.Context, through uint64) {
	if ctx.Err() != nil {
		return
	}
	r.asked = max(r.asked, through)
	for r.count < len(r.queue) && r.asked < r.last {
		r.asked++
		r.start(ctx, r.asked)
	}
}

func (r *expiryReadAhead) next(ctx context.Context, through uint64) expiryRead {
	for r.count > 0 && r.queue[r.head].asked <= through {
		r.take()
	}
	r.refill(ctx, through)
	if r.count == 0 || r.queue[r.head].asked != through+1 {
		return r.relays.readExpiryAt(ctx, through+1, r.relays.expiry.order.Add(1))
	}
	return <-r.take()
}

func (m *sessionRelays) passExpiryMessages(ctx, calls context.Context, c *expiryCycle) error {
	observed, err := m.cfg.known.Observe(calls, expiryWalkBudget)
	if err != nil {
		return err
	}
	if !observed.CaughtUp {
		return errExpiryCopyBehind
	}
	if m.expiry.floors == nil {
		m.expiry.floors = map[string]expiryFloorRead{}
	}
	readCtx, cancelReads := context.WithCancel(calls)
	ahead := &expiryReadAhead{relays: m}
	defer func() {
		cancelReads()
		ahead.wg.Wait()
	}()
	saved := c.walk
	var walkErr error
	for walkErr == nil {
		if c.spent(m) {
			break
		}
		if c.walk.Through-saved.Through >= expiryWalkBatch {
			if stored, err := m.saveExpiryWalk(ctx, c, m.expiry.revision); err != nil || !stored {
				return err
			}
			saved = c.walk
		}
		if !c.read {
			walkErr = m.nextExpiry(readCtx, c, ahead)
			continue
		}
		if !c.due() {
			break
		}
		var done bool
		if done, walkErr = m.oweExpiryMessage(calls, c); !done {
			break
		}
		c.walk.Through, c.walk.PassedAt = c.next.Sequence, c.next.Time.UnixMilli()
		c.next, c.nextOrder, c.read = bus.StoredMessage{}, 0, false
	}
	cancelReads()
	m.expiry.stopped = session.ExpiryKey{}
	if c.behind() {
		m.expiry.stopped = session.ExpiryKey{StreamID: c.walk.StreamID, Sequence: c.walk.Through}
	}
	if c.walk == saved {
		return walkErr
	}
	_, err = m.saveExpiryWalk(ctx, c, m.expiry.revision)
	return errors.Join(walkErr, err)
}

func (m *sessionRelays) noteExpiryDeletions(stream bus.ExpiryStreamState) {
	unlisted := stream.Deleted > expiryDeletedListed
	if unlisted && !m.expiry.unlisted {
		m.logger.Warn("the stream has more deleted sequences than the expiry walk reads a list of; until it has fewer, a message that the server cannot load counts as deleted, and its loss is told to nobody",
			slog.String("stream_id", stream.StreamID), slog.Int("num_deleted", stream.Deleted), slog.Int("listed_through", expiryDeletedListed))
	}
	m.expiry.unlisted = unlisted
}

func (m *sessionRelays) noteExpiryAge(c *expiryCycle) {
	if c.next.Sequence == 0 {
		m.expiry.oldest.Store(0)
		m.expiry.behind = false
		return
	}
	m.expiry.oldest.Store(c.next.Time.UnixNano())
	age := c.now.Sub(c.next.Time)
	behind := age >= c.stream.MaxAge/6*5
	if behind && !m.expiry.behind {
		m.logger.Warn(expiryWalkBehindLine,
			slog.String("stream_id", c.stream.StreamID), slog.Uint64("stream_seq", c.next.Sequence),
			slog.Duration("age", age), slog.Duration("max_age", c.stream.MaxAge))
	}
	m.expiry.behind = behind
}

func (m *sessionRelays) expiryPlaceAgeSeconds() float64 {
	if m == nil {
		return 0
	}
	oldest := m.expiry.oldest.Load()
	if oldest == 0 {
		return 0
	}
	return m.clk().Now().Sub(time.Unix(0, oldest)).Seconds()
}

func (m *sessionRelays) expiryFrontOverdueSeconds() float64 {
	if m == nil {
		return 0
	}
	since := m.expiry.overdue.Load()
	if since == 0 {
		return 0
	}
	return m.clk().Now().Sub(time.Unix(0, since)).Seconds()
}

func (m *sessionRelays) expiryKnownFromAgeSeconds() float64 {
	if m == nil || m.cfg.known == nil {
		return 0
	}
	walk, placed := m.cfg.known.CachedExpiryWalk()
	if !placed || walk.KnownFromMovedAt == 0 {
		return 0
	}
	age := m.clk().Now().Sub(time.UnixMilli(walk.KnownFromMovedAt)).Seconds()
	if age < 0 {
		return 0
	}
	return age
}

func placeExpiryWalk(held session.ExpiryWalk, found bool, stream bus.ExpiryStreamState, now time.Time) session.ExpiryWalk {
	if selectedControl == "older-walk-counts-as-noting" {
		return placeExpiryWalkControlOlderWalkCountsAsNoting(held, found, stream, now)
	}
	front := max(stream.First, 1)
	if !found || held.StreamID != stream.StreamID {
		return session.ExpiryWalk{
			StreamID: stream.StreamID, KnownFrom: front, KnownFromMovedAt: now.UnixMilli(), Through: front - 1, EarlyDrop: stream.EarlyDrop,
			NotedFrom: front,
		}
	}
	walk := held
	if walk.Through > stream.Last {
		walk.KnownFrom, walk.Through = max(walk.KnownFrom, walk.Through+1), front-1
	}
	if front > walk.Through+1 {
		walk.KnownFrom, walk.Through = max(walk.KnownFrom, front), front-1
	}
	if walk.EarlyDrop && !stream.EarlyDrop {
		walk.KnownFrom = max(walk.KnownFrom, stream.Last+1)
	}
	walk.EarlyDrop = stream.EarlyDrop
	if walk.NotedFrom == 0 {
		walk.NotedFrom = walk.Through + 1
	}
	walk.NotedFrom = max(walk.NotedFrom, walk.KnownFrom)
	if walk.KnownFrom != held.KnownFrom {
		walk.KnownFromMovedAt = now.UnixMilli()
	}
	return walk
}

func placeExpiryWalkControlOlderWalkCountsAsNoting(held session.ExpiryWalk, found bool, stream bus.ExpiryStreamState, now time.Time) session.ExpiryWalk {
	front := max(stream.First, 1)
	if !found || held.StreamID != stream.StreamID {
		return session.ExpiryWalk{
			StreamID: stream.StreamID, KnownFrom: front, KnownFromMovedAt: now.UnixMilli(), Through: front - 1, EarlyDrop: stream.EarlyDrop,
			NotedFrom: front,
		}
	}
	walk := held
	if walk.Through > stream.Last {
		walk.KnownFrom, walk.Through = max(walk.KnownFrom, walk.Through+1), front-1
	}
	if front > walk.Through+1 {
		walk.KnownFrom, walk.Through = max(walk.KnownFrom, front), front-1
	}
	if walk.EarlyDrop && !stream.EarlyDrop {
		walk.KnownFrom = max(walk.KnownFrom, stream.Last+1)
	}
	walk.EarlyDrop = stream.EarlyDrop
	walk.NotedFrom = max(walk.NotedFrom, walk.KnownFrom)
	if walk.KnownFrom != held.KnownFrom {
		walk.KnownFromMovedAt = now.UnixMilli()
	}
	return walk
}

func (m *sessionRelays) walkExpiryControlPruned(ctx context.Context, now time.Time) error {
	c := m.newExpiryCycle(now)
	m.cfg.client.ResumeStoredReads()
	known := m.cfg.known
	// A walk without the right to read the sessions' consumers counts mail that a session has read as unread.
	if known == nil || m.delivery.configuredNoGrant() {
		return nil
	}
	ctx, cancel := clock.WithShownTimeout(m.clk(), ctx, expiryWalkBudget)
	defer cancel()
	m.oweLate(ctx)
	place, walkErr := m.moveExpiryPlace(ctx, c)
	if place.StreamID == "" {
		place, _ = known.CachedExpiryWalk()
	}
	if place.StreamID == "" {
		return walkErr
	}
	return errors.Join(walkErr, m.reconcileRunning(ctx, place.StreamID, c.stream, c.term))
}
