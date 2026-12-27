package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/session"
)

const expiryRefillReads = 512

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
	var unread, owed, passed []expiryRecipient
	for _, recipient := range recipients {
		if m.expiry.floors[recipient.record.SessionID].floor >= c.next.Sequence {
			passed = append(passed, recipient)
		} else if expiryReaches(recipient.record, c.walk.StreamID, c.next) {
			unread = append(unread, recipient)
		}
	}
	for window := range slices.Chunk(unread, expiryWalkReadAhead) {
		if spent() {
			return false, nil
		}
		if err := m.readExpiryFloors(ctx, window); err != nil {
			return false, err
		}
		for _, recipient := range window {
			if m.expiry.floors[recipient.record.SessionID].floor >= c.next.Sequence {
				passed = append(passed, recipient)
			} else {
				owed = append(owed, recipient)
			}
		}
	}
	// A floor settles the message only if the message was still stored after the floor was read, which the
	// message's own read shows where it was sent after the floor's answer.
	unproven := slices.DeleteFunc(passed, func(recipient expiryRecipient) bool {
		return m.expiry.floors[recipient.record.SessionID].order < c.nextOrder
	})
	if len(unproven) > 0 {
		exists, err := m.cfg.client.StoredMessageExists(ctx, c.next.Sequence)
		if err != nil {
			return false, err
		}
		if !exists {
			owed = append(owed, slices.DeleteFunc(unproven, func(recipient expiryRecipient) bool {
				return !expiryReaches(recipient.record, c.walk.StreamID, c.next)
			})...)
		}
	}
	for _, recipient := range owed {
		if spent() {
			return false, nil
		}
		if err := m.recordOwed(ctx, recipient.record.SessionID, recipient.owed); err != nil {
			return false, err
		}
	}
	return true, nil
}

func (m *sessionRelays) readExpiryFloors(ctx context.Context, recipients []expiryRecipient) error {
	reads := make([]expiryFloorRead, len(recipients))
	errs := make([]error, len(recipients))
	var wg sync.WaitGroup
	for i, recipient := range recipients {
		wg.Go(func() {
			reads[i].floor, errs[i] = m.expiryFloor(ctx, recipient.record.SessionID)
			reads[i].order = m.expiry.order.Load()
		})
	}
	wg.Wait()
	for i, recipient := range recipients {
		if errs[i] != nil {
			return errs[i]
		}
		m.expiry.floors[recipient.record.SessionID] = reads[i]
	}
	return nil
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
		if expiry.OwesSettled() || len(expiry.Refill) > 0 {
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
	var failed []error
	for _, sessionID := range m.cfg.known.OwedSessions() {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(failed, err)...)
		}
		if entry, state := m.sessions.Lookup(sessionID); state != session.Live || entry.MachineID != m.machineID {
			continue
		}
		if err := m.updateExpiry(ctx, sessionID, func(record *session.KnownSession) error {
			return m.reconcileExpiry(ctx, record, streamID, nil)
		}); err != nil {
			failed = append(failed, fmt.Errorf("reconcile what %s is owed: %w", sessionID, err))
		}
	}
	return errors.Join(failed...)
}

func (m *sessionRelays) reconcileExpiry(ctx context.Context, record *session.KnownSession, streamID string, done *session.ExpiryKey) error {
	expiry := record.Expiry
	if expiry == nil || len(expiry.Owed)+len(expiry.Refill) == 0 {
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
		ended, err := m.expiryEnded(ctx, streamID, owed)
		if err != nil {
			return err
		}
		switch {
		case ended:
			cleared, lost = append(cleared, owed), append(lost, owed)
		case floor >= owed.Sequence:
			cleared = append(cleared, owed)
		default:
			kept = append(kept, owed)
		}
	}
	if len(cleared)+len(expiry.Refill) == 0 {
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

// expiryEnded reports whether owed has left the stream at streamID by its age. A miss alone does not show it, so
// the stream's front is read after the miss, and a message at or behind the front is asked for once more.
func (m *sessionRelays) expiryEnded(ctx context.Context, streamID string, owed session.ExpiryCandidate) (bool, error) {
	if owed.StreamID != streamID {
		return true, nil
	}
	for range 2 {
		exists, err := m.cfg.client.StoredMessageExists(ctx, owed.Sequence)
		if err != nil || exists {
			return false, err
		}
		stream, err := m.cfg.client.ExpiryStream(ctx)
		if err != nil {
			return false, err
		}
		if stream.StreamID != streamID || stream.First > owed.Sequence {
			return true, nil
		}
	}
	return false, nil
}

// refillExpiry records the next message still stored of each cleared set, and goes on with the searches that an
// earlier refill left unfinished: at its bound, or at a message that the server cannot load. A set's Sequence is the last one accounted for. What left the stream between
// it and the front was read by nobody, so it is a loss of that set unless a saved position covers it: a floor
// moves past expired mail too, and shows nothing of it.
func (m *sessionRelays) refillExpiry(ctx context.Context, record *session.KnownSession, streamID string, floor uint64, cleared []session.ExpiryCandidate) error {
	expiry := record.Expiry
	ofStream := func(set session.ExpiryCandidate) bool { return set.StreamID == streamID }
	var searches []session.ExpiryRefill
	var sets []session.ExpiryCandidate
	for _, left := range expiry.Refill {
		if left.StreamID == streamID {
			searches, sets = append(searches, left), append(sets, left.Sets...)
		}
	}
	expiry.Refill = nil
	if open := slices.DeleteFunc(slices.Clone(cleared), func(set session.ExpiryCandidate) bool { return !ofStream(set) }); len(open) > 0 {
		oldest := slices.MinFunc(open, func(a, b session.ExpiryCandidate) int { return cmp.Compare(a.Sequence, b.Sequence) })
		for _, filter := range bus.SessionConsumerFilters(sessionConsumerFilter(record.SessionID, record.Topics)) {
			searches = append(searches, session.ExpiryRefill{StreamID: streamID, Filter: filter, From: oldest.Sequence + 1, Sets: open})
		}
		sets = append(sets, open...)
	}
	if len(sets) == 0 {
		return nil
	}
	stream, err := m.cfg.client.ExpiryStream(ctx)
	if err != nil || stream.StreamID != streamID {
		return err
	}
	owner := bus.WithStoredReadOwner(ctx, bus.AgentReadOwner, record.SessionID)
	reads := 0
	for _, search := range searches {
		unfilled := slices.Clone(search.Sets)
		for sequence := max(search.From, floor+1); sequence <= stream.Last && len(unfilled) > 0; {
			stored, err := m.cfg.client.NextStoredMessage(owner, search.Filter, sequence)
			if errors.Is(err, nats.ErrMsgNotFound) {
				break
			}
			unreadable := errors.Is(err, bus.ErrUnreadableSubject)
			if unreadable {
				stored.Sequence = sequence
			} else if err != nil {
				return err
			}
			if stored.Sequence > stream.Last {
				break
			}
			if unreadable || reads == expiryRefillReads {
				for i := range unfilled {
					unfilled[i].Sequence = stored.Sequence - 1
				}
				expiry.Refill = append(expiry.Refill, session.ExpiryRefill{StreamID: streamID, Filter: search.Filter, From: stored.Sequence, Sets: unfilled})
				break
			}
			reads++
			sequence = stored.Sequence + 1
			if m.expirySkips(stored, stream.MaxAge) || !expiryReaches(*record, streamID, stored) ||
				expiry.Settles(streamID, stored.Sequence, stored.Sequence) {
				continue
			}
			next := m.expiryCandidate(record.SessionID, streamID, stored)
			expiry.Owe(next)
			unfilled = slices.DeleteFunc(unfilled, func(set session.ExpiryCandidate) bool { return set.AccessFacts.Equal(next.AccessFacts) })
		}
	}
	front, err := m.cfg.client.ExpiryStream(ctx)
	if err != nil || front.StreamID != streamID {
		return err
	}
	for _, set := range sets {
		if first := set.Sequence + 1; front.First > first && !expiry.Settles(streamID, first, front.First-1) {
			set.Sequence = first
			expiry.Lose(set)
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
			if len(expiry.Report.Losses)+len(expiry.Report.Notices) == 0 {
				expiry.Report = nil
			}
		}
		return m.reconcileExpiry(ctx, record, walk.StreamID, &key)
	}); err != nil {
		m.logger.Warn("session relay could not record a settled message; if it expires, the session can be told that messages may be missing",
			slog.String("session_id", sessionID), slog.Uint64("stream_seq", key.Sequence), slog.String("error", err.Error()))
	}
}
