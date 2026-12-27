package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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
	expiryWalkReadAhead = 64
	expiryWalkBudget    = 20 * time.Second

	// Each deleted sequence takes up to 11 bytes of the server's list, and a leaf node drops its connection for an
	// answer over the hub's max_payload, 1 MiB by default.
	expiryDeletedListed = 1 << 16
)

const expiryWalkBehindLine = "the expiry walk is behind: the oldest message it has not passed is within a sixth of the stream's max_age of its end, and if it ends first the walk knows of no session that is owed it"

var expiryWalkLease = listenerPresenceInterval + expiryWalkBudget

var (
	errExpiryCopyBehind   = errors.New("the listener's copy of the known-session records is behind their bucket")
	errExpiryReadUnproven = errors.New("the stream did not answer for a message that it can still hold")
	errExpiryUnreadable   = errors.New("the server holds a message that it cannot load")
	errExpiryStreamMoved  = errors.New("the notification stream changed during the expiry walk")
	errExpiryBudgetSpent  = errors.New("the expiry walk spent its budget on sequences the stream skipped")
)

// expiryFloorRead is a consumer's floor and how many of the walk's message reads had been sent when it was answered.
type expiryFloorRead struct {
	floor uint64
	order uint64
}

type expiryWalker struct {
	revision uint64
	stopped  session.ExpiryKey
	floors   map[string]expiryFloorRead
	order    atomic.Uint64
	behind   bool
	oldest   atomic.Int64
	// deleted are the sequences that the stream deletedOf lists as deleted.
	deleted   []uint64
	deletedOf string
	// unreadable is the last message named in the log as one that the server cannot load.
	unreadable session.ExpiryKey
	unlisted   bool
}

type expiryCycle struct {
	now       time.Time
	until     time.Time
	stream    bus.ExpiryStreamState
	walk      session.ExpiryWalk
	savedFrom uint64
	next      bus.StoredMessage
	nextOrder uint64
	read      bool
	listed    bool
}

func (c *expiryCycle) due() bool {
	return c.next.Sequence != 0 && !c.next.Time.After(c.now.Add(-c.stream.MaxAge/3*2))
}

func (m *sessionRelays) walkExpiry(ctx context.Context, now time.Time) error {
	known := m.cfg.known
	if known == nil {
		return nil
	}
	ctx, cancel := clock.WithShownTimeout(m.clk(), ctx, expiryWalkBudget)
	defer cancel()
	place, walkErr := m.moveExpiryPlace(ctx, now)
	if place.StreamID == "" {
		place, _ = known.CachedExpiryWalk()
	}
	if place.StreamID == "" {
		return walkErr
	}
	return errors.Join(walkErr, m.reconcileRunning(ctx, place.StreamID))
}

func (m *sessionRelays) moveExpiryPlace(ctx context.Context, now time.Time) (session.ExpiryWalk, error) {
	c := &expiryCycle{now: now, until: m.clk().Now().Add(expiryWalkBudget / 2)}
	calls, cancel := clock.WithShownTimeout(m.clk(), ctx, expiryWalkBudget/4*3)
	defer cancel()
	leads, err := m.leadExpiryWalk(calls, c)
	if m.expiry.stopped != (session.ExpiryKey{StreamID: c.walk.StreamID, Sequence: c.walk.Through}) {
		m.expiry.floors = nil
	}
	if err == nil && leads {
		err = m.passExpiryMessages(ctx, calls, c)
	}
	if c.read {
		m.noteExpiryAge(c)
	}
	if c.stream.StreamID != "" {
		m.noteExpiryDeletions(c.stream)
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
		if err := m.readNextExpiry(ctx, c); err != nil {
			return false, err
		}
		owned := found && revision == m.expiry.revision
		if placed && !owned && c.now.Sub(time.UnixMilli(held.StoredAt)).Abs() < expiryWalkLease {
			return false, nil
		}
		if found && c.walk == held && (owned || !c.due()) {
			return c.due(), nil
		}
		stored, err := m.saveExpiryWalk(ctx, c, revision)
		if err != nil {
			return false, err
		}
		if !stored {
			continue
		}
		return c.due(), nil
	}
}

func (m *sessionRelays) saveExpiryWalk(ctx context.Context, c *expiryCycle, revision uint64) (bool, error) {
	c.walk.StoredAt = c.now.UnixMilli()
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

func (m *sessionRelays) readNextExpiry(ctx context.Context, c *expiryCycle) error {
	c.next, c.nextOrder, c.read = bus.StoredMessage{}, 0, c.stream.MaxAge <= 0
	if c.read {
		return nil
	}
	stored, err := m.nextStoredExpiry(ctx, c.walk.Through+1)
	if err != nil {
		return err
	}
	c.next, err = m.proveExpiryNext(ctx, c, stored)
	if errors.Is(err, errExpiryBudgetSpent) {
		return nil
	}
	c.read = err == nil
	return err
}

// nextStoredExpiry answers a zero message where the stream answers that it holds none.
func (m *sessionRelays) nextStoredExpiry(ctx context.Context, sequence uint64) (bus.StoredMessage, error) {
	stored, err := m.cfg.client.NextStoredInStream(ctx, sequence)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return bus.StoredMessage{}, nil
	}
	return stored, err
}

// readExpiryFront reads the stream again and moves c's place and known-from behind whatever has left its front unread.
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

// proveExpiryNext returns the message after c's place, given the stream's answer for it (zero for none).
// An answer that skips a sequence does not show that the message is gone (bus.Client.StoredMessageExists), so
// each skipped sequence is asked for by itself, and the stream's front is read after that miss: a sequence
// before the front ended unread. One at or behind it is passed only where the stream lists it as deleted
// (firstUndeletedExpiry): any other is a message that the server cannot load, and the place waits before it until it
// answers or expires.
func (m *sessionRelays) proveExpiryNext(ctx context.Context, c *expiryCycle, answer bus.StoredMessage) (bus.StoredMessage, error) {
	for answer.Sequence != c.walk.Through+1 {
		if err := m.readExpiryFront(ctx, c); err != nil {
			return bus.StoredMessage{}, err
		}
		expected := c.walk.Through + 1
		if answer.Sequence == expected {
			break
		}
		if answer.Sequence != 0 && answer.Sequence < expected {
			var err error
			if answer, err = m.nextStoredExpiry(ctx, expected); err != nil {
				return bus.StoredMessage{}, err
			}
			continue
		}
		last := c.stream.Last
		if answer.Sequence != 0 {
			last = answer.Sequence - 1
		}
		if expected > last {
			return bus.StoredMessage{}, nil
		}
		if !m.clk().Now().Before(c.until) {
			return bus.StoredMessage{}, errExpiryBudgetSpent
		}
		last = min(last, expected+expiryWalkReadAhead-1)
		held, err := m.firstStoredExpiry(ctx, expected, last)
		if err != nil {
			return bus.StoredMessage{}, err
		}
		if held != 0 {
			last = held - 1
		}
		if last >= expected {
			if err := m.readExpiryFront(ctx, c); err != nil {
				return bus.StoredMessage{}, err
			}
			if c.walk.Through >= expected {
				continue
			}
			unreadable, err := m.firstUndeletedExpiry(ctx, c, expected, last)
			if err != nil {
				return bus.StoredMessage{}, err
			}
			if unreadable != 0 {
				c.walk.Through = unreadable - 1
				m.reportUnreadableExpiry(session.ExpiryKey{StreamID: c.walk.StreamID, Sequence: unreadable})
				return bus.StoredMessage{}, fmt.Errorf("%w: %d", errExpiryUnreadable, unreadable)
			}
			c.walk.Through = last
		}
		if held != 0 {
			if answer, err = m.nextStoredExpiry(ctx, held); err != nil {
				return bus.StoredMessage{}, err
			}
			if answer.Sequence != held {
				return bus.StoredMessage{}, fmt.Errorf("%w: %d", errExpiryReadUnproven, held)
			}
		}
	}
	return answer, nil
}

// firstStoredExpiry asks for each sequence from first through last at once, and returns the first one still stored, or 0.
func (m *sessionRelays) firstStoredExpiry(ctx context.Context, first, last uint64) (uint64, error) {
	exists := make([]bool, last-first+1)
	errs := make([]error, len(exists))
	var wg sync.WaitGroup
	for i := range exists {
		wg.Go(func() { exists[i], errs[i] = m.cfg.client.StoredMessageExists(ctx, first+uint64(i)) })
	}
	wg.Wait()
	for i, held := range exists {
		if errs[i] != nil {
			return 0, errs[i]
		}
		if held {
			return first + uint64(i), nil
		}
	}
	return 0, nil
}

func (m *sessionRelays) reportUnreadableExpiry(message session.ExpiryKey) {
	if m.expiry.unreadable == message {
		return
	}
	m.expiry.unreadable = message
	m.logger.Error("the server holds a message that it cannot load; the expiry walk waits before it until the server loads it or it expires",
		slog.String("stream_id", message.StreamID), slog.Uint64("stream_seq", message.Sequence))
}

// firstUndeletedExpiry returns the first sequence from first through last that both reads missed and the stream does
// not list as deleted, which is a message that the server holds and cannot load, or 0. The list costs the server and
// the network, and a deleted sequence stays deleted, so the walker keeps the list and reads it again only for a
// sequence that it lacks, once in a cycle. A stream with more deleted sequences than an answer can safely hold is not
// asked: there a sequence that both reads missed counts as deleted.
func (m *sessionRelays) firstUndeletedExpiry(ctx context.Context, c *expiryCycle, first, last uint64) (uint64, error) {
	if c.stream.Deleted == 0 {
		return first, nil
	}
	if c.stream.Deleted > expiryDeletedListed {
		return 0, nil
	}
	if m.expiry.deletedOf != c.walk.StreamID {
		m.expiry.deleted, m.expiry.deletedOf = nil, c.walk.StreamID
	}
	undeleted := func() uint64 {
		for sequence := first; sequence <= last; sequence++ {
			if _, deleted := slices.BinarySearch(m.expiry.deleted, sequence); !deleted {
				return sequence
			}
		}
		return 0
	}
	if sequence := undeleted(); sequence == 0 {
		return 0, nil
	} else if c.listed {
		return 0, fmt.Errorf("%w: %d", errExpiryReadUnproven, sequence)
	}
	streamID, deleted, err := m.cfg.client.DeletedSequences(ctx)
	if err != nil {
		return 0, err
	}
	if streamID != c.walk.StreamID {
		return 0, errExpiryStreamMoved
	}
	m.expiry.deleted, c.listed = deleted, true
	return undeleted(), nil
}

type expiryRead struct {
	asked  uint64
	order  uint64
	stored bus.StoredMessage
	err    error
}

type expiryReadAhead struct {
	relays *sessionRelays
	last   uint64
	asked  uint64
	queue  [expiryWalkReadAhead]<-chan expiryRead
	head   int
	count  int
	wg     sync.WaitGroup
}

func (r *expiryReadAhead) start(ctx context.Context, sequence uint64) {
	answer := make(chan expiryRead, 1)
	r.queue[(r.head+r.count)%len(r.queue)] = answer
	r.count++
	order := r.relays.expiry.order.Add(1)
	r.wg.Go(func() {
		stored, err := r.relays.nextStoredExpiry(ctx, sequence)
		answer <- expiryRead{asked: sequence, order: order, stored: stored, err: err}
	})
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

// next returns the stream's answer to the read for the sequence after through.
func (r *expiryReadAhead) next(ctx context.Context, through uint64) expiryRead {
	for {
		r.refill(ctx, through)
		if r.count == 0 {
			order := r.relays.expiry.order.Add(1)
			stored, err := r.relays.nextStoredExpiry(ctx, through+1)
			return expiryRead{asked: through + 1, order: order, stored: stored, err: err}
		}
		read := <-r.queue[r.head]
		r.queue[r.head] = nil
		r.head = (r.head + 1) % len(r.queue)
		r.count--
		if read.asked > through {
			return read
		}
	}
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
	ahead := &expiryReadAhead{relays: m, last: c.stream.Last}
	defer func() {
		cancelReads()
		ahead.wg.Wait()
	}()
	saved := c.walk
	var walkErr error
	for passed := 1; walkErr == nil && c.due(); passed++ {
		var done bool
		if done, walkErr = m.oweExpiryMessage(calls, c); !done {
			break
		}
		c.walk.Through = c.next.Sequence
		if passed%expiryWalkBatch == 0 {
			if stored, err := m.saveExpiryWalk(ctx, c, m.expiry.revision); err != nil || !stored {
				return err
			}
			saved = c.walk
		}
		read := ahead.next(readCtx, c.walk.Through)
		if walkErr = read.err; walkErr != nil {
			break
		}
		var next bus.StoredMessage
		if next, walkErr = m.proveExpiryNext(calls, c, read.stored); walkErr != nil {
			break
		}
		if next.Sequence != read.stored.Sequence {
			read.order = 0
		}
		c.next, c.nextOrder, ahead.last = next, read.order, c.stream.Last
	}
	cancelReads()
	m.expiry.stopped = session.ExpiryKey{}
	if c.due() {
		m.expiry.stopped = session.ExpiryKey{StreamID: c.walk.StreamID, Sequence: c.walk.Through}
	}
	if errors.Is(walkErr, errExpiryBudgetSpent) {
		walkErr = nil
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

// placeExpiryWalk moves a place onto what stream still holds. Known-from only ever grows on one stream, and it
// passes each sequence that the walk can no longer vouch for.
func placeExpiryWalk(held session.ExpiryWalk, found bool, stream bus.ExpiryStreamState, now time.Time) session.ExpiryWalk {
	front := max(stream.First, 1)
	if !found || held.StreamID != stream.StreamID {
		return session.ExpiryWalk{
			StreamID: stream.StreamID, KnownFrom: front, KnownFromMovedAt: now.UnixMilli(), Through: front - 1, EarlyDrop: stream.EarlyDrop,
		}
	}
	walk := held
	if walk.Through > stream.Last {
		// New mail takes the numbers up to the old place again, and records still name the mail that had them.
		walk.KnownFrom, walk.Through = max(walk.KnownFrom, walk.Through+1), front-1
	}
	if front > walk.Through+1 {
		walk.KnownFrom, walk.Through = max(walk.KnownFrom, front), front-1
	}
	if walk.EarlyDrop && !stream.EarlyDrop {
		walk.KnownFrom = max(walk.KnownFrom, stream.Last+1)
	}
	walk.EarlyDrop = stream.EarlyDrop
	if walk.KnownFrom != held.KnownFrom {
		walk.KnownFromMovedAt = now.UnixMilli()
	}
	return walk
}
