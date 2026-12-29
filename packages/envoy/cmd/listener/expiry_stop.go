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
	before    map[string][]seqRanges
	answered  map[string]*seqRanges
}

func (m *sessionRelays) watchStop(sessionID string) *stopEvidence {
	if m == nil {
		return nil
	}
	e := &stopEvidence{
		relays: m, sessionID: sessionID,
		before: map[string][]seqRanges{}, answered: map[string]*seqRanges{},
	}
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	for record := range m.records {
		if record.sessionID != sessionID {
			continue
		}
		e.startedLocked(record)
		for streamID, done := range record.done {
			e.before[streamID] = append(e.before[streamID], slices.Clone(done.answered))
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
	if e.answered[key.StreamID] == nil {
		e.answered[key.StreamID] = &seqRanges{}
	}
	e.answered[key.StreamID].add(key.Sequence)
}

func (e *stopEvidence) hasAnsweredLocked(key session.ExpiryKey) bool {
	since := e.answered[key.StreamID]
	return since != nil && since.contains(key.Sequence) ||
		slices.ContainsFunc(e.before[key.StreamID], func(answered seqRanges) bool { return answered.contains(key.Sequence) })
}

func (e *stopEvidence) hasAnswered(key session.ExpiryKey) bool {
	e.relays.framesMu.Lock()
	defer e.relays.framesMu.Unlock()
	return e.hasAnsweredLocked(key)
}

func (e *stopEvidence) heardNoAnswer() bool {
	e.relays.framesMu.Lock()
	defer e.relays.framesMu.Unlock()
	if len(e.answered) != 0 {
		return false
	}
	for _, before := range e.before {
		if slices.ContainsFunc(before, func(answered seqRanges) bool { return len(answered) != 0 }) {
			return false
		}
	}
	return true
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

func (m *sessionDelivery) keepSettledPosition(ctx context.Context, sessionID string, evidence *stopEvidence) {
	relays := m.expiryRelays()
	if relays == nil {
		return
	}
	registration, err := relays.judgeStop(ctx, sessionID, evidence)
	if err != nil {
		m.logger.Warn("listener could not save a session's position before its consumer's delete; the session can be told of mail it had read",
			slog.String("session_id", sessionID), slog.String("error", errors.Join(err, registration).Error()))
		return
	}
	if registration != nil {
		m.logger.Warn("listener could not read whether a stopping session has registered again; a loss that it returns to can be told an hour late",
			slog.String("session_id", sessionID), slog.String("error", registration.Error()))
	}
	m.settleLateAnswers(ctx, sessionID, evidence)
}

func (m *sessionRelays) judgeStop(ctx context.Context, sessionID string, evidence *stopEvidence) (registration, err error) {
	look, err := m.lookAtOneExpiry(ctx, sessionID)
	if err != nil || look.answer == nil {
		return nil, err
	}
	read := evidence.judgement(look)
	walk, _ := m.expiryWalkOf(read.StreamID)
	err = m.cfg.known.UpdateExpiry(ctx, sessionID, func(record *session.KnownSession, _ uint64) error {
		registration = nil
		if record.Expiry == nil {
			record.Expiry = &session.KnownExpiry{StreamID: read.StreamID}
		}
		record.Expiry.Reconcile(m.writtenExpiry(read))
		record.Expiry.KeepSettled(session.ExpirySettled{StreamID: read.StreamID, FirstSequence: max(look.stream.First, walk.Through+1), Sequence: look.answer.Position.Floor})
		_, err := m.sessions.RefreshFromLeader(ctx, sessionID)
		switch {
		case errors.Is(err, nats.ErrKeyNotFound):
			record.Expiry.Stop()
		case err != nil:
			registration = err
		}
		return nil
	})
	if err == nil {
		m.expiryGone(sessionID, read)
	}
	return registration, err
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
