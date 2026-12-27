package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	expiryWalkBatch     = 256
	expiryWalkReadAhead = 64
	expiryWalkBudget    = 20 * time.Second
	expiryRefillReads   = 512
)

const expiryWalkBehindLine = "the expiry walk is behind: the oldest message it has not passed is within a sixth of the stream's max_age of its end, and if it ends first the sessions owed it are told only that messages may be missing"

var expiryWalkLease = listenerPresenceInterval + expiryWalkBudget

var errExpiryCopyBehind = errors.New("the listener's copy of the known-session records is behind their bucket")

type expiryWalker struct {
	revision uint64
	stopped  session.ExpiryKey
	floors   map[string]uint64
	behind   bool
	oldest   atomic.Int64
}

type expiryCycle struct {
	now    time.Time
	until  time.Time
	stream bus.ExpiryStreamState
	walk   session.ExpiryWalk
	next   bus.StoredMessage
	read   bool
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
		var opened bool
		c.walk, opened = placeExpiryWalk(held, found, c.stream, c.now)
		if err := m.readNextExpiry(ctx, c); err != nil {
			return false, err
		}
		owned := found && revision == m.expiry.revision
		if found && !owned && held.StreamID == c.stream.StreamID && c.now.Sub(time.UnixMilli(held.StoredAt)).Abs() < expiryWalkLease {
			return false, nil
		}
		moved := !found || opened || c.walk.StreamID != held.StreamID || c.walk.Through != held.Through ||
			c.walk.EarlyDrop != held.EarlyDrop || len(c.walk.Ranges) != len(held.Ranges)
		if !moved && (owned || !c.due()) {
			return c.due(), nil
		}
		stored, err := m.saveExpiryWalk(ctx, c, revision)
		if err != nil {
			return false, err
		}
		if !stored {
			continue
		}
		if opened {
			unread := c.walk.Ranges[len(c.walk.Ranges)-1]
			m.logger.Warn("messages can have left the stream before the expiry walk read them; each session that may have been owed one is told once that messages may be missing",
				slog.String("stream_id", unread.StreamID), slog.Uint64("first_seq", unread.FirstSequence),
				slog.Uint64("through_seq", unread.Through), slog.Bool("early_drop", c.stream.EarlyDrop))
		}
		return c.due(), nil
	}
}

func (m *sessionRelays) saveExpiryWalk(ctx context.Context, c *expiryCycle, revision uint64) (bool, error) {
	c.walk.StoredAt = c.now.UnixMilli()
	written, stored, err := m.cfg.known.WriteExpiryWalk(ctx, c.walk, revision)
	if stored {
		m.expiry.revision = written
	}
	return stored, err
}

func (m *sessionRelays) readNextExpiry(ctx context.Context, c *expiryCycle) error {
	var next bus.StoredMessage
	if c.stream.MaxAge > 0 {
		var err error
		if next, err = m.cfg.client.NextStoredMessage(ctx, ">", c.walk.Through+1); err != nil && !errors.Is(err, nats.ErrMsgNotFound) {
			return err
		}
	}
	c.next, c.read = next, true
	return nil
}

type expiryRead struct {
	stored bus.StoredMessage
	err    error
}

type expiryReadAhead struct {
	client *bus.Client
	stream bus.ExpiryStreamState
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
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		stored, err := r.client.NextStoredMessage(ctx, ">", sequence)
		answer <- expiryRead{stored: stored, err: err}
	}()
}

func (r *expiryReadAhead) refill(ctx context.Context, through uint64) {
	if ctx.Err() != nil {
		return
	}
	r.asked = max(r.asked, through)
	for r.count < len(r.queue) && r.asked < r.stream.Last {
		r.asked++
		r.start(ctx, r.asked)
	}
}

func (r *expiryReadAhead) next(ctx context.Context, through uint64) (bus.StoredMessage, error) {
	for {
		r.refill(ctx, through)
		if r.count == 0 {
			stored, err := r.client.NextStoredMessage(ctx, ">", through+1)
			if errors.Is(err, nats.ErrMsgNotFound) {
				return bus.StoredMessage{}, nil
			}
			return stored, err
		}
		read := <-r.queue[r.head]
		r.queue[r.head] = nil
		r.head = (r.head + 1) % len(r.queue)
		r.count--
		if errors.Is(read.err, nats.ErrMsgNotFound) {
			continue
		}
		if read.err != nil {
			return bus.StoredMessage{}, read.err
		}
		if read.stored.Sequence > through {
			return read.stored, nil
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
		m.expiry.floors = map[string]uint64{}
	}
	readCtx, cancelReads := context.WithCancel(calls)
	ahead := &expiryReadAhead{client: m.cfg.client, stream: c.stream}
	defer func() {
		cancelReads()
		ahead.wg.Wait()
	}()
	saved := c.walk.Through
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
			saved = c.walk.Through
		}
		var next bus.StoredMessage
		if next, walkErr = ahead.next(readCtx, c.walk.Through); walkErr == nil {
			c.next, c.read = next, true
		}
	}
	cancelReads()
	m.expiry.stopped = session.ExpiryKey{}
	if c.due() {
		m.expiry.stopped = session.ExpiryKey{StreamID: c.walk.StreamID, Sequence: c.walk.Through}
	}
	if c.walk.Through == saved {
		return walkErr
	}
	_, err = m.saveExpiryWalk(ctx, c, m.expiry.revision)
	return errors.Join(walkErr, err)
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

func placeExpiryWalk(held session.ExpiryWalk, found bool, stream bus.ExpiryStreamState, now time.Time) (walk session.ExpiryWalk, opened bool) {
	walk = held
	gone := max(stream.First, 1) - 1
	if !found || held.StreamID != stream.StreamID {
		walk = session.ExpiryWalk{StreamID: stream.StreamID, Through: gone}
	}
	kept := now.Add(-session.KnownSessionRetention).UnixMilli()
	walk.Ranges = slices.DeleteFunc(slices.Clone(walk.Ranges), func(r session.ExpiryRange) bool { return r.StoredAt < kept })
	through := uint64(0)
	switch {
	case stream.EarlyDrop && !walk.EarlyDrop:
		through = stream.Last
	case !stream.EarlyDrop:
		through = gone
	}
	if through > walk.Through {
		opened = true
		walk.Ranges = append(walk.Ranges, session.ExpiryRange{
			StreamID: walk.StreamID, FirstSequence: walk.Through + 1, Through: through, StoredAt: now.UnixMilli(),
		})
	}
	walk.EarlyDrop = stream.EarlyDrop && (walk.EarlyDrop || opened)
	walk.Through = max(walk.Through, gone)
	return walk, opened
}

func (m *sessionRelays) expirySkips(stored bus.StoredMessage, maxAge time.Duration) bool {
	if bus.ListenerOwnLaneOf(stored.Subject) != "" || stored.EndsBefore(maxAge) {
		return true
	}
	canonical := m.cfg.repositoryRenames.CanonicalTopic(stored.Subject)
	if contracts.GitHubCICopyReferenceStreamSubject(canonical) == "" {
		return false
	}
	var envelope contracts.Envelope
	if json.Unmarshal(stored.Data, &envelope) != nil || envelope.Topic != stored.Subject {
		return false
	}
	envelope.Topic = canonical
	_, reference := contracts.DecodeGitHubCICopyReference(canonical, envelope)
	return reference
}

func (m *sessionRelays) expiryCandidate(sessionID, streamID string, stored bus.StoredMessage) session.ExpiryCandidate {
	return session.ExpiryCandidate{
		StreamID: streamID, Sequence: stored.Sequence, Subject: stored.Subject, StoredAt: stored.Time.UnixMilli(),
		AccessFacts: m.expiryAccessFacts(sessionID, stored),
	}
}

func (m *sessionRelays) oweExpiryMessage(ctx context.Context, c *expiryCycle) (bool, error) {
	spent := func() bool { return !m.clk().Now().Before(c.until) }
	if spent() {
		return false, nil
	}
	if m.expirySkips(c.next, c.stream.MaxAge) {
		return true, nil
	}
	recipients, err := m.expiryRecipients(c.walk.StreamID, c.next)
	if err != nil {
		return false, err
	}
	var passed []expiryRecipient
	for _, recipient := range recipients {
		sessionID := recipient.record.SessionID
		if m.expiry.floors[sessionID] < c.next.Sequence {
			if !expiryReaches(recipient.record, c.walk.StreamID, c.next) {
				continue
			}
			if spent() {
				return false, nil
			}
			floor, err := m.expiryFloor(ctx, sessionID)
			if err != nil {
				return false, err
			}
			if floor < c.next.Sequence {
				if err := m.recordOwed(ctx, sessionID, recipient.owed); err != nil {
					return false, err
				}
				continue
			}
			m.expiry.floors[sessionID] = floor
		}
		passed = append(passed, recipient)
	}
	if len(passed) == 0 {
		return true, nil
	}
	exists, err := m.cfg.client.StoredMessageExists(ctx, c.next.Sequence)
	if err != nil || exists {
		return err == nil, err
	}
	for _, recipient := range passed {
		if !expiryReaches(recipient.record, c.walk.StreamID, c.next) {
			continue
		}
		if spent() {
			return false, nil
		}
		if err := m.recordOwed(ctx, recipient.record.SessionID, recipient.owed); err != nil {
			return false, err
		}
	}
	return true, nil
}

func (m *sessionRelays) expiryFloor(ctx context.Context, sessionID string) (uint64, error) {
	floor, _, err := m.cfg.client.SessionReadFloor(ctx, sessionID)
	if err != nil && ctx.Err() == nil && lostConnection(err) == nil {
		return 0, nil
	}
	return floor, err
}

type expiryRecipient struct {
	record session.KnownSession
	owed   session.ExpiryCandidate
}

func (m *sessionRelays) expiryRecipients(streamID string, stored bus.StoredMessage) ([]expiryRecipient, error) {
	known := m.cfg.known
	var recipients []expiryRecipient
	add := func(record session.KnownSession, owed session.ExpiryCandidate) {
		if !record.Expiry.Covers(owed) {
			recipients = append(recipients, expiryRecipient{record: record, owed: owed})
		}
	}
	if rest, agent := strings.CutPrefix(stored.Subject, contracts.AgentTopicPrefix); agent {
		matched := map[string]session.KnownSession{}
		known.MatchEach(stored.Subject, func(record session.KnownSession) { matched[record.SessionID] = record })
		inbox := rest
		if _, target, scoped := strings.Cut(rest, "."); scoped {
			inbox = target
		}
		if record, held := known.Get(inbox); held {
			matched[inbox] = record
		}
		for sessionID, record := range matched {
			add(record, m.expiryCandidate(sessionID, streamID, stored))
		}
	} else {
		owed := m.expiryCandidate("", streamID, stored)
		known.MatchEach(stored.Subject, func(record session.KnownSession) { add(record, owed) })
	}
	if err := known.ReadErr(); err != nil {
		return nil, err
	}
	if !known.Opened() {
		return nil, session.ErrKnownSessionsUnavailable
	}
	return recipients, nil
}

func expiryReaches(record session.KnownSession, streamID string, stored bus.StoredMessage) bool {
	var topics []string
	for _, topic := range record.Topics {
		if !record.Expiry.Followed(streamID, topic, stored.Sequence) {
			continue
		}
		if slices.ContainsFunc(contracts.TopicForms(topic), func(form string) bool { return bus.SubjectContains(form, stored.Subject) }) {
			topics = append(topics, topic)
		}
	}
	filters := bus.SessionConsumerFilters(sessionConsumerFilter(record.SessionID, topics))
	return slices.ContainsFunc(filters, func(filter string) bool { return bus.SubjectContains(filter, stored.Subject) })
}

func (m *sessionRelays) recordOwed(ctx context.Context, sessionID string, next session.ExpiryCandidate) error {
	return m.updateExpiry(ctx, sessionID, func(record *session.KnownSession) error {
		if record.Expiry == nil {
			record.Expiry = &session.KnownExpiry{StreamID: next.StreamID}
		}
		expiry := record.Expiry
		if expiry.Covers(next) {
			return nil
		}
		if expiry.OwesSettled() {
			if err := m.reconcileExpiry(ctx, record, next.StreamID, nil); err != nil {
				return err
			}
		}
		expiry.Owe(next)
		return nil
	})
}

func (m *sessionRelays) updateExpiry(ctx context.Context, sessionID string, change func(record *session.KnownSession) error) error {
	err := m.cfg.known.UpdateExpiry(ctx, sessionID, change)
	if errors.Is(err, kvchunk.ErrDamaged) {
		m.logger.Warn("the expiry walk skipped a known-session record it cannot read",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
		return nil
	}
	return err
}

func (m *sessionRelays) reconcileRunning(ctx context.Context, streamID string) error {
	for _, sessionID := range m.cfg.known.OwedSessions() {
		if entry, state := m.sessions.Lookup(sessionID); state != session.Live || entry.MachineID != m.machineID {
			continue
		}
		if err := m.updateExpiry(ctx, sessionID, func(record *session.KnownSession) error {
			return m.reconcileExpiry(ctx, record, streamID, nil)
		}); err != nil {
			return err
		}
	}
	return nil
}

func (m *sessionRelays) reconcileExpiry(ctx context.Context, record *session.KnownSession, streamID string, done *session.ExpiryKey) error {
	expiry := record.Expiry
	if expiry == nil || len(expiry.Owed) == 0 {
		return nil
	}
	floor, err := m.expiryFloor(ctx, record.SessionID)
	if err != nil {
		return err
	}
	var kept, cleared, lost []session.ExpiryCandidate
	for _, owed := range expiry.Owed {
		if (done != nil && owed.Key() == *done) || expiry.Settles(owed.StreamID, owed.Sequence, owed.Sequence) {
			cleared = append(cleared, owed)
			continue
		}
		exists := false
		if owed.StreamID == streamID {
			if exists, err = m.cfg.client.StoredMessageExists(ctx, owed.Sequence); err != nil {
				return err
			}
		}
		switch {
		case !exists:
			cleared, lost = append(cleared, owed), append(lost, owed)
		case floor >= owed.Sequence:
			cleared = append(cleared, owed)
		default:
			kept = append(kept, owed)
		}
	}
	if len(cleared) == 0 {
		return nil
	}
	expiry.Owed = kept
	if err := m.refillExpiry(ctx, record, streamID, floor, cleared); err != nil {
		return err
	}
	for _, owed := range lost {
		expiry.Lose(owed)
	}
	return nil
}

func (m *sessionRelays) refillExpiry(ctx context.Context, record *session.KnownSession, streamID string, floor uint64, cleared []session.ExpiryCandidate) error {
	open := slices.DeleteFunc(slices.Clone(cleared), func(set session.ExpiryCandidate) bool { return set.StreamID != streamID })
	if len(open) == 0 {
		return nil
	}
	oldest := slices.MinFunc(open, func(a, b session.ExpiryCandidate) int { return cmp.Compare(a.Sequence, b.Sequence) })
	first := max(oldest.Sequence, floor) + 1
	stream, err := m.cfg.client.ExpiryStream(ctx)
	if err != nil {
		return err
	}
	if stream.StreamID != streamID || first > stream.Last {
		return nil
	}
	reads := 0
	for _, filter := range bus.SessionConsumerFilters(sessionConsumerFilter(record.SessionID, record.Topics)) {
		unfilled := slices.Clone(open)
		for sequence := first; sequence <= stream.Last && len(unfilled) > 0; {
			stored, err := m.cfg.client.NextStoredMessage(ctx, filter, sequence)
			if errors.Is(err, nats.ErrMsgNotFound) {
				break
			}
			if err != nil {
				return err
			}
			if stored.Sequence > stream.Last {
				break
			}
			sequence = stored.Sequence + 1
			reads++
			if reads > expiryRefillReads {
				for _, set := range unfilled {
					set.Sequence, set.Subject, set.StoredAt = stored.Sequence, stored.Subject, stored.Time.UnixMilli()
					record.Expiry.Owe(set)
				}
				break
			}
			if m.expirySkips(stored, stream.MaxAge) || !expiryReaches(*record, streamID, stored) ||
				record.Expiry.Settles(streamID, stored.Sequence, stored.Sequence) {
				continue
			}
			next := m.expiryCandidate(record.SessionID, streamID, stored)
			record.Expiry.Owe(next)
			unfilled = slices.DeleteFunc(unfilled, func(set session.ExpiryCandidate) bool { return set.AccessFacts.Equal(next.AccessFacts) })
		}
	}
	return nil
}

func (m *sessionRelays) owesExpiry(sessionID string, key session.ExpiryKey) bool {
	record, held := m.cfg.known.Get(sessionID)
	return held && record.Expiry.Holds(key)
}

func (m *sessionRelays) settleWithheld(sessionID, streamID string, sequence uint64) {
	key := session.ExpiryKey{StreamID: streamID, Sequence: sequence}
	if m.owesExpiry(sessionID, key) {
		m.settleExpiry(sessionID, key)
	}
}

func (m *sessionRelays) settleExpiry(sessionID string, key session.ExpiryKey) {
	walk, placed := m.cfg.known.CachedExpiryWalk()
	if !placed {
		return
	}
	ctx, cancel := clock.WithShownTimeout(m.clk(), context.Background(), relayRestartCallBudget())
	defer cancel()
	if err := m.updateExpiry(ctx, sessionID, func(record *session.KnownSession) error {
		expiry := record.Expiry
		if !expiry.Holds(key) {
			return nil
		}
		expiry.Lost = slices.DeleteFunc(expiry.Lost, func(lost session.ExpiryCandidate) bool { return lost.Key() == key })
		if expiry.Report != nil {
			expiry.Report.Losses = slices.DeleteFunc(expiry.Report.Losses, func(lost session.ExpiryKey) bool { return lost == key })
			if len(expiry.Report.Losses)+len(expiry.Report.Ranges) == 0 {
				expiry.Report = nil
			}
		}
		return m.reconcileExpiry(ctx, record, walk.StreamID, &key)
	}); err != nil {
		m.logger.Warn("session relay could not record a settled message; if it expires, the session can be told that messages may be missing",
			slog.String("session_id", sessionID), slog.Uint64("stream_seq", key.Sequence), slog.String("error", err.Error()))
	}
}

func (m *sessionRelays) expiryWalkOf(streamID string) (session.ExpiryWalk, bool) {
	walk, placed := m.cfg.known.CachedExpiryWalk()
	return walk, placed && walk.StreamID == streamID
}

func (m *sessionRelays) judgesExpiry(sessionID, streamID string) bool {
	if m == nil || m.cfg.known == nil {
		return false
	}
	if _, placed := m.expiryWalkOf(streamID); !placed {
		return false
	}
	_, held := m.cfg.known.Get(sessionID)
	return held
}

type expiryNotice struct {
	key      session.ExpiryKey
	confirms bool
}

func expiryPending(expiry *session.KnownExpiry, walk session.ExpiryWalk) bool {
	if expiry == nil {
		return len(walk.Ranges) > 0
	}
	return len(expiry.Owed) > 0 || len(expiry.Lost) > 0 || expiry.Report != nil || slices.ContainsFunc(walk.Ranges, expiry.OwesRange)
}

func (m *sessionRelays) expiryNotice(ctx context.Context, sessionID, streamID string, confirmed *session.ExpiryKey) (*expiryNotice, error) {
	walk, placed := m.expiryWalkOf(streamID)
	if !placed {
		return nil, nil
	}
	if held, known := m.cfg.known.Get(sessionID); !known || (confirmed == nil && !expiryPending(held.Expiry, walk)) {
		return nil, nil
	}
	var notice *expiryNotice
	fresh := false
	err := m.updateExpiry(ctx, sessionID, func(record *session.KnownSession) error {
		notice, fresh = nil, false
		if record.Expiry == nil {
			record.Expiry = &session.KnownExpiry{StreamID: streamID}
		}
		expiry := record.Expiry
		if confirmed != nil {
			expiry.Confirm(*confirmed)
		}
		if err := m.reconcileExpiry(ctx, record, walk.StreamID, nil); err != nil {
			return err
		}
		if expiry.Report != nil && m.reportStands(sessionID, expiry) {
			notice = &expiryNotice{key: expiry.Report.Key, confirms: expiry.ConfirmsGap}
			return nil
		}
		expiry.Report = nil
		report := session.ExpiryReport{}
		for _, lost := range expiry.Lost {
			if m.expiryVerdict(sessionID, lost.AccessFacts).action == framePass {
				report.Losses = append(report.Losses, lost.Key())
			}
		}
		for _, unread := range walk.Ranges {
			if expiry.OwesRange(unread) {
				report.Ranges = append(report.Ranges, unread.Key())
			}
		}
		keys := slices.Concat(report.Losses, report.Ranges)
		if len(keys) == 0 {
			return nil
		}
		report.Key = slices.MinFunc(keys, func(a, b session.ExpiryKey) int {
			return cmp.Or(cmp.Compare(a.Sequence, b.Sequence), cmp.Compare(a.StreamID, b.StreamID))
		})
		expiry.Report = &report
		notice, fresh = &expiryNotice{key: report.Key, confirms: expiry.ConfirmsGap}, true
		return nil
	})
	if err != nil {
		return nil, err
	}
	if fresh {
		m.gaps.count()
	}
	return notice, nil
}

func (m *sessionRelays) reportStands(sessionID string, expiry *session.KnownExpiry) bool {
	return len(expiry.Report.Ranges) > 0 || slices.ContainsFunc(expiry.Lost, func(lost session.ExpiryCandidate) bool {
		return slices.Contains(expiry.Report.Losses, lost.Key()) && m.expiryVerdict(sessionID, lost.AccessFacts).action == framePass
	})
}

func (m *sessionRelays) expiryTold(ctx context.Context, sessionID string, key session.ExpiryKey) {
	ctx, cancel := clock.WithShownTimeout(m.clk(), ctx, relayRestartCallBudget())
	defer cancel()
	if err := m.updateExpiry(ctx, sessionID, func(record *session.KnownSession) error {
		if record.Expiry != nil && !record.Expiry.ConfirmsGap {
			record.Expiry.Confirm(key)
		}
		return nil
	}); err != nil {
		m.logger.Warn("listener could not record that a session was told of missing messages; it can be told again",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
	}
}

func (m *sessionDelivery) expiryRelays() *sessionRelays {
	if m == nil {
		return nil
	}
	relays, ok := m.relay.(*sessionRelays)
	if !ok || relays == nil || relays.cfg.known == nil {
		return nil
	}
	return relays
}

func (m *sessionDelivery) keepSettledPosition(ctx context.Context, sessionID string) {
	relays := m.expiryRelays()
	if relays == nil {
		return
	}
	streamID, first, floor, found, err := m.consumers.SettledPosition(ctx, sessionID)
	owesSettled := false
	if err == nil && found {
		err = relays.updateExpiry(ctx, sessionID, func(record *session.KnownSession) error {
			if record.Expiry == nil {
				record.Expiry = &session.KnownExpiry{StreamID: streamID}
			}
			record.Expiry.KeepSettled(session.ExpirySettled{StreamID: streamID, FirstSequence: first, Sequence: floor})
			owesSettled = record.Expiry.OwesSettled()
			return nil
		})
	}
	if err != nil {
		m.logger.Warn("listener could not save a session's position before its consumer's delete; the session can be told of mail it had read",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
		return
	}
	if !owesSettled {
		return
	}
	// The consumer's delete shares ctx's budget, and a refill can read hundreds of messages.
	refill, cancel := clock.WithShownTimeout(m.clk(), ctx, sessionConsumerCallTimeout/2)
	defer cancel()
	if err := relays.updateExpiry(refill, sessionID, func(record *session.KnownSession) error {
		return relays.reconcileExpiry(refill, record, streamID, nil)
	}); err != nil {
		m.logger.Warn("listener could not record the next message a stopping session is owed; if it expires before the walk or a registration of the session records it, the session is not told",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
	}
}

func (m *sessionDelivery) registeredExpiry(body listenerwire.SubscribeRequest, outcome sessionDeliveryOutcome) *session.KnownExpiry {
	if m.expiryRelays() == nil || outcome.answer == nil || outcome.answer.StreamID == "" {
		return nil
	}
	return &session.KnownExpiry{
		StreamID: outcome.answer.StreamID, RegisteredAfter: outcome.streamLast, ConfirmsGap: subscribeDelivery(body).ConfirmsGap,
	}
}

func (d *listenerDeps) tellExpiry(ctx context.Context, body listenerwire.SubscribeRequest, answer *listenerwire.SubscribeResponse, logger *logging.Logger) (told func()) {
	relays := d.consumers.expiryRelays()
	if relays == nil || answer.Delivery == nil {
		return nil
	}
	var confirmed *session.ExpiryKey
	if key := subscribeDelivery(body).ConfirmedGap; key != nil {
		confirmed = &session.ExpiryKey{StreamID: key.StreamID, Sequence: key.Sequence}
	}
	noticeCtx, cancel := clock.WithShownTimeout(d.clk(), ctx, knownRecordWriteBound())
	defer cancel()
	notice, err := relays.expiryNotice(noticeCtx, body.SessionID, answer.Delivery.StreamID, confirmed)
	if err != nil {
		logger.Warn("listener could not judge a session's expired mail; its next registration asks again",
			slog.String("session_id", body.SessionID), slog.String("error", err.Error()))
	}
	if notice == nil {
		return nil
	}
	delivery := *answer.Delivery
	delivery.Gap = new(true)
	answer.Delivery = &delivery
	if notice.confirms {
		delivery.GapKey = &listenerwire.GapKey{StreamID: notice.key.StreamID, Sequence: notice.key.Sequence}
		return nil
	}
	return func() { relays.expiryTold(context.WithoutCancel(ctx), body.SessionID, notice.key) }
}
