package main

import (
	"context"
	"errors"
	"log/slog"
	"slices"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/session"
)

type stopEvidence struct {
	relays    *sessionRelays
	sessionID string
	last      *relayRecord
	answered  map[string][]seqRanges
}

func (m *sessionRelays) watchStop(sessionID string) *stopEvidence {
	if m == nil {
		return nil
	}
	e := &stopEvidence{relays: m, sessionID: sessionID, answered: map[string][]seqRanges{}}
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	for record := range m.records {
		if record.sessionID != sessionID {
			continue
		}
		e.startedLocked(record)
		for streamID, done := range record.done {
			if len(done.answered) != 0 {
				e.answered[streamID] = append(e.answered[streamID], slices.Clone(done.answered))
			}
		}
	}
	if m.stops == nil {
		m.stops = map[string][]*stopEvidence{}
	}
	m.stops[sessionID] = append(m.stops[sessionID], e)
	return e
}

func (e *stopEvidence) release() {
	if e == nil {
		return
	}
	e.relays.framesMu.Lock()
	defer e.relays.framesMu.Unlock()
	stops := slices.DeleteFunc(e.relays.stops[e.sessionID], func(stop *stopEvidence) bool { return stop == e })
	if len(stops) == 0 {
		delete(e.relays.stops, e.sessionID)
		return
	}
	e.relays.stops[e.sessionID] = stops
}

func (e *stopEvidence) startedLocked(record *relayRecord) {
	if record.expiry.progress != nil && !record.superseded {
		e.last = record
	}
}

func (e *stopEvidence) answeredLocked(key session.ExpiryKey) {
	if len(e.answered[key.StreamID]) == 0 {
		e.answered[key.StreamID] = make([]seqRanges, 1)
	}
	e.answered[key.StreamID][0].add(key.Sequence)
}

func (e *stopEvidence) hasAnsweredLocked(key session.ExpiryKey) bool {
	return slices.ContainsFunc(e.answered[key.StreamID], func(answered seqRanges) bool { return answered.contains(key.Sequence) })
}

func (e *stopEvidence) hasAnswered(key session.ExpiryKey) bool {
	e.relays.framesMu.Lock()
	defer e.relays.framesMu.Unlock()
	return e.hasAnsweredLocked(key)
}

func (e *stopEvidence) heardNoAnswer() bool {
	e.relays.framesMu.Lock()
	defer e.relays.framesMu.Unlock()
	return len(e.answered) == 0
}

func (e *stopEvidence) judgement(look expiryLook) session.ExpiryRead {
	read := e.relays.expiryReadOf(e.sessionID, look)
	standing := read.Answered
	read.Answered = func(sequence uint64) bool {
		return e.hasAnswered(session.ExpiryKey{StreamID: read.StreamID, Sequence: sequence}) || standing(sequence)
	}
	e.relays.framesMu.Lock()
	defer e.relays.framesMu.Unlock()
	if e.last != nil && e.last.expiry.streamID == read.StreamID {
		old := expiryOld(read.Now, read.MaxAge)
		read.Unanswered = append(read.Unanswered, e.last.expiry.progress.Unanswered(old)...)
		read.Proof = e.last.expiry.progress.Limit(read.Proof, old)
	}
	read.Unanswered = slices.DeleteFunc(read.Unanswered, func(message session.ExpiryCandidate) bool { return e.hasAnsweredLocked(message.Key()) })
	return read
}

type sessionEntryRead func(ctx context.Context, sessionID string) (session.SessionEntry, error)

func (m *sessionDelivery) keepSettledPosition(ctx context.Context, readEntry sessionEntryRead, sessionID string, evidence *stopEvidence) (registered bool, unread error) {
	relays := m.expiryRelays()
	if relays == nil {
		return false, nil
	}
	registered, unread, err := relays.judgeStop(ctx, readEntry, sessionID, evidence)
	switch {
	case unread != nil:
		return false, unread
	case err != nil:
		m.logger.Warn("listener could not save a session's position before its consumer's delete; the session can be told of mail it had read",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
	case !registered:
		m.settleLateAnswers(ctx, sessionID, evidence)
	}
	return registered, nil
}

func (m *sessionRelays) judgeStop(ctx context.Context, readEntry sessionEntryRead, sessionID string, evidence *stopEvidence) (registered bool, unread, err error) {
	look, err := m.lookAtOneExpiry(ctx, sessionID)
	if err != nil || look.answer == nil {
		return false, nil, err
	}
	read := evidence.judgement(look)
	walk, _ := m.expiryWalkOf(read.StreamID)
	err = m.cfg.known.UpdateExpiry(ctx, sessionID, func(record *session.KnownSession, _ uint64) error {
		_, err := readEntry(ctx, sessionID)
		registered = err == nil
		switch {
		case registered && record.Expiry.Untold():
			record.Expiry.Stop()
			return nil
		case registered:
			return nil
		case !errors.Is(err, nats.ErrKeyNotFound):
			unread = err
			return err
		}
		if record.Expiry == nil {
			record.Expiry = &session.KnownExpiry{StreamID: read.StreamID}
		}
		record.Expiry.Reconcile(m.writtenExpiry(read))
		record.Expiry.KeepSettled(session.ExpirySettled{StreamID: read.StreamID, FirstSequence: max(look.stream.First, walk.Through+1), Sequence: look.answer.Position.Floor})
		record.Expiry.Stop()
		return nil
	})
	if err == nil && !registered {
		m.expiryGone(sessionID, read)
	}
	return registered, unread, err
}

func (m *sessionDelivery) settleLateAnswers(ctx context.Context, sessionID string, evidence *stopEvidence) {
	relays := m.expiryRelays()
	if relays == nil {
		return
	}
	if err := relays.settleStopped(ctx, sessionID, evidence); err != nil {
		m.logger.Warn("listener could not take what a session answered during its stop off the session's record; the session can be told of mail it had read",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
	}
}

func (m *sessionRelays) settleStopped(ctx context.Context, sessionID string, evidence *stopEvidence) error {
	if evidence.heardNoAnswer() {
		return nil
	}
	answered := func(owed session.ExpiryCandidate) bool { return evidence.hasAnswered(owed.Key()) }
	if record, held := m.cfg.known.Get(sessionID); held && (record.Expiry == nil || !slices.ContainsFunc(record.Expiry.Owed, answered)) {
		return nil
	}
	return m.cfg.known.UpdateExpiry(ctx, sessionID, func(record *session.KnownSession, _ uint64) error {
		if record.Expiry == nil {
			return nil
		}
		for _, owed := range slices.Clone(record.Expiry.Owed) {
			if answered(owed) {
				record.Expiry.Withhold(owed.Key())
			}
		}
		return nil
	})
}
