package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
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
	expiryWalkBatch   = 256
	expiryWalkBudget  = 20 * time.Second
	expiryRefillReads = 512
)

func (m *sessionRelays) walkExpiry(ctx context.Context, now time.Time) error {
	known := m.cfg.known
	if known == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, expiryWalkBudget)
	defer cancel()
	held, revision, found, err := known.ReadExpiryWalk(ctx)
	if err != nil {
		return err
	}
	stream, err := m.cfg.client.ExpiryStream(ctx)
	if err != nil {
		return err
	}
	walk, opened := placeExpiryWalk(held, found, stream, now)
	save := func() (bool, error) {
		walk.StoredAt = now.UnixMilli()
		written, stored, err := known.WriteExpiryWalk(ctx, walk, revision)
		revision = written
		return stored, err
	}
	if !found || opened || walk.StreamID != held.StreamID || walk.Through != held.Through ||
		walk.EarlyDrop != held.EarlyDrop || len(walk.Ranges) != len(held.Ranges) {
		if stored, err := save(); err != nil || !stored {
			return err
		}
	}
	if opened {
		unread := walk.Ranges[len(walk.Ranges)-1]
		m.logger.Warn("messages can have left the stream before the expiry walk read them; each session that may have been owed one is told once that messages may be missing",
			slog.String("stream_id", unread.StreamID), slog.Uint64("first_seq", unread.FirstSequence),
			slog.Uint64("through_seq", unread.Through), slog.Bool("early_drop", stream.EarlyDrop))
	}
	cutoff := now.Add(-stream.MaxAge / 3 * 2)
	until := time.Now().Add(expiryWalkBudget / 2)
	for more := stream.MaxAge > 0; more; {
		batch, err := m.readExpiryBatch(ctx, walk, stream.MaxAge, cutoff, until)
		if err != nil {
			return err
		}
		for sessionID, owed := range batch.owed {
			if err := m.recordOwed(ctx, sessionID, walk.StreamID, owed); err != nil {
				return err
			}
		}
		more = batch.more
		if batch.through == walk.Through {
			break
		}
		walk.Through = batch.through
		if stored, err := save(); err != nil || !stored {
			return err
		}
	}
	return m.reconcileRunning(ctx, walk)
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

type expiryBatch struct {
	owed    map[string][]session.ExpiryCandidate
	through uint64
	more    bool
}

func (m *sessionRelays) readExpiryBatch(ctx context.Context, walk session.ExpiryWalk, maxAge time.Duration, cutoff, until time.Time) (expiryBatch, error) {
	batch := expiryBatch{owed: map[string][]session.ExpiryCandidate{}, through: walk.Through}
	floors := map[string]uint64{}
	for range expiryWalkBatch {
		if !time.Now().Before(until) {
			return batch, nil
		}
		stored, err := m.cfg.client.NextStoredMessage(ctx, ">", batch.through+1)
		if errors.Is(err, nats.ErrMsgNotFound) {
			return batch, nil
		}
		if err != nil {
			return expiryBatch{}, err
		}
		if stored.Time.After(cutoff) {
			return batch, nil
		}
		if !m.expirySkips(stored, maxAge) {
			recipients, err := m.unsettledRecipients(ctx, walk.StreamID, stored, floors)
			if err != nil {
				return expiryBatch{}, err
			}
			for _, sessionID := range recipients {
				next := m.expiryCandidate(sessionID, walk.StreamID, stored)
				if !slices.ContainsFunc(batch.owed[sessionID], func(owed session.ExpiryCandidate) bool { return owed.AccessFacts.Equal(next.AccessFacts) }) {
					batch.owed[sessionID] = append(batch.owed[sessionID], next)
				}
			}
		}
		batch.through = stored.Sequence
	}
	batch.more = true
	return batch, nil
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

func (m *sessionRelays) unsettledRecipients(ctx context.Context, streamID string, stored bus.StoredMessage, floors map[string]uint64) ([]string, error) {
	recipients, err := m.expiryRecipients(streamID, stored)
	if err != nil {
		return nil, err
	}
	var unsettled, passed []string
	for _, record := range recipients {
		if record.Expiry.Settles(streamID, stored.Sequence, stored.Sequence) {
			continue
		}
		floor, read := floors[record.SessionID]
		if !read {
			if floor, err = m.expiryFloor(ctx, record.SessionID); err != nil {
				return nil, err
			}
			floors[record.SessionID] = floor
		}
		if floor >= stored.Sequence {
			passed = append(passed, record.SessionID)
			continue
		}
		unsettled = append(unsettled, record.SessionID)
	}
	if len(passed) == 0 {
		return unsettled, nil
	}
	exists, err := m.cfg.client.StoredMessageExists(ctx, stored.Sequence)
	if err != nil {
		return nil, err
	}
	if !exists {
		unsettled = append(unsettled, passed...)
	}
	return unsettled, nil
}

func (m *sessionRelays) expiryFloor(ctx context.Context, sessionID string) (uint64, error) {
	floor, _, err := m.cfg.client.SessionReadFloor(ctx, sessionID)
	if err != nil && ctx.Err() == nil && lostConnection(err) == nil {
		return 0, nil
	}
	return floor, err
}

func (m *sessionRelays) expiryRecipients(streamID string, stored bus.StoredMessage) ([]session.KnownSession, error) {
	known := m.cfg.known
	matched := map[string]session.KnownSession{}
	known.MatchEach(stored.Subject, func(record session.KnownSession) { matched[record.SessionID] = record })
	if rest, agent := strings.CutPrefix(stored.Subject, contracts.AgentTopicPrefix); agent {
		sessionID := rest
		if _, target, scoped := strings.Cut(rest, "."); scoped {
			sessionID = target
		}
		if record, held := known.Get(sessionID); held {
			matched[sessionID] = record
		}
	}
	if err := known.ReadErr(); err != nil {
		return nil, err
	}
	if !known.Opened() {
		return nil, session.ErrKnownSessionsUnavailable
	}
	var recipients []session.KnownSession
	for _, record := range matched {
		if expiryReaches(record, streamID, stored) {
			recipients = append(recipients, record)
		}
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

func (m *sessionRelays) recordOwed(ctx context.Context, sessionID, streamID string, owed []session.ExpiryCandidate) error {
	return m.updateExpiry(ctx, sessionID, func(record *session.KnownSession) error {
		if record.Expiry == nil {
			record.Expiry = &session.KnownExpiry{StreamID: streamID}
		}
		for _, next := range owed {
			if !record.Expiry.Settles(next.StreamID, next.Sequence, next.Sequence) {
				record.Expiry.Owe(next)
			}
		}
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

func (m *sessionRelays) reconcileRunning(ctx context.Context, walk session.ExpiryWalk) error {
	for _, sessionID := range m.cfg.known.OwedSessions() {
		if entry, state := m.sessions.Lookup(sessionID); state != session.Live || entry.MachineID != m.machineID {
			continue
		}
		if err := m.updateExpiry(ctx, sessionID, func(record *session.KnownSession) error {
			return m.reconcileExpiry(ctx, record, walk, nil)
		}); err != nil {
			return err
		}
	}
	return nil
}

func (m *sessionRelays) reconcileExpiry(ctx context.Context, record *session.KnownSession, walk session.ExpiryWalk, done *session.ExpiryKey) error {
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
		if owed.StreamID == walk.StreamID {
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
	if err := m.refillExpiry(ctx, record, walk, floor, cleared); err != nil {
		return err
	}
	for _, owed := range lost {
		expiry.Lose(owed)
	}
	return nil
}

func (m *sessionRelays) refillExpiry(ctx context.Context, record *session.KnownSession, walk session.ExpiryWalk, floor uint64, cleared []session.ExpiryCandidate) error {
	open := slices.DeleteFunc(slices.Clone(cleared), func(set session.ExpiryCandidate) bool { return set.StreamID != walk.StreamID })
	if len(open) == 0 {
		return nil
	}
	oldest := slices.MinFunc(open, func(a, b session.ExpiryCandidate) int { return cmp.Compare(a.Sequence, b.Sequence) })
	first := max(oldest.Sequence, floor) + 1
	if first > walk.Through {
		return nil
	}
	stream, err := m.cfg.client.ExpiryStream(ctx)
	if err != nil {
		return err
	}
	reads := 0
	for _, filter := range bus.SessionConsumerFilters(sessionConsumerFilter(record.SessionID, record.Topics)) {
		unfilled := slices.Clone(open)
		for sequence := first; sequence <= walk.Through && len(unfilled) > 0; {
			stored, err := m.cfg.client.NextStoredMessage(ctx, filter, sequence)
			if errors.Is(err, nats.ErrMsgNotFound) {
				break
			}
			if err != nil {
				return err
			}
			if stored.Sequence > walk.Through {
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
			if m.expirySkips(stored, stream.MaxAge) || !expiryReaches(*record, walk.StreamID, stored) ||
				record.Expiry.Settles(walk.StreamID, stored.Sequence, stored.Sequence) {
				continue
			}
			next := m.expiryCandidate(record.SessionID, walk.StreamID, stored)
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
		return m.reconcileExpiry(ctx, record, walk, &key)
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
		if err := m.reconcileExpiry(ctx, record, walk, nil); err != nil {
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
	if err == nil && found {
		err = relays.updateExpiry(ctx, sessionID, func(record *session.KnownSession) error {
			if record.Expiry == nil {
				record.Expiry = &session.KnownExpiry{StreamID: streamID}
			}
			record.Expiry.KeepSettled(session.ExpirySettled{StreamID: streamID, FirstSequence: first, Sequence: floor})
			return nil
		})
	}
	if err != nil {
		m.logger.Warn("listener could not save a session's position before its consumer's delete; the session can be told of mail it had read",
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
