package main

import (
	"context"
	"errors"
	"log/slog"
	"slices"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
)

type stopEvidence struct {
	relays    *sessionRelays
	sessionID string
	progress  map[string][]*session.ExpiryProgress
	last      *session.ExpiryProgress
	before    map[string][]seqRanges
	answered  map[string]*seqRanges
}

func (m *sessionRelays) watchStop(sessionID string) *stopEvidence {
	if m == nil {
		return nil
	}
	e := &stopEvidence{
		relays: m, sessionID: sessionID,
		progress: map[string][]*session.ExpiryProgress{}, before: map[string][]seqRanges{}, answered: map[string]*seqRanges{},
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
	progress := record.expiry.progress
	if progress == nil {
		return
	}
	e.progress[record.expiry.streamID] = append(e.progress[record.expiry.streamID], progress)
	if !record.superseded {
		e.last = progress
	}
}

func (m *sessionRelays) tellStopsLocked(sessionID string, key session.ExpiryKey) {
	for _, stop := range m.stops[sessionID] {
		if stop.answered[key.StreamID] == nil {
			stop.answered[key.StreamID] = &seqRanges{}
		}
		stop.answered[key.StreamID].add(key.Sequence)
	}
}

func (e *stopEvidence) hasAnswered(key session.ExpiryKey) bool {
	e.relays.framesMu.Lock()
	defer e.relays.framesMu.Unlock()
	since := e.answered[key.StreamID]
	return since != nil && since.contains(key.Sequence) ||
		slices.ContainsFunc(e.before[key.StreamID], func(answered seqRanges) bool { return answered.contains(key.Sequence) })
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

func (e *stopEvidence) judgement(stream bus.ExpiryStreamState, position bus.SessionPosition) (session.ExpiryRead, []session.ExpiryProof) {
	read := e.relays.expiryReadOf(e.sessionID, expiryLook{stream: stream})
	old := expiryOld(read.Now, read.MaxAge)
	young := e.relays.expiryYoung(read.StreamID, old)
	read.Unanswered = nil
	read.Answered = func(sequence uint64) bool {
		return e.hasAnswered(session.ExpiryKey{StreamID: stream.StreamID, Sequence: sequence})
	}
	e.relays.framesMu.Lock()
	defer e.relays.framesMu.Unlock()
	relays := e.progress[stream.StreamID]
	for _, relay := range relays {
		read.Unanswered = append(read.Unanswered, relay.Unanswered(old)...)
	}
	return read, session.ProveEach(position, relays, e.last, young, old)
}

// keepSettledPosition judges a stopping session's record by its consumer, which is about to be deleted, and keeps what
// that consumer settles of the mail that the walk has still to pass. Its losses are then due at the session's return,
// unless the session has registered again.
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
		m.logger.Warn("listener could not read whether a stopping session has registered again; what the session had read is saved, and a loss it returns to can be told an hour late",
			slog.String("session_id", sessionID), slog.String("error", registration.Error()))
	}
	m.settleLateAnswers(ctx, sessionID, evidence)
}

func (m *sessionRelays) judgeStop(ctx context.Context, sessionID string, evidence *stopEvidence) (registration, err error) {
	look, err := m.lookAtOneExpiry(ctx, sessionID)
	if err != nil || look.answer == nil {
		return nil, err
	}
	stream, position := look.stream, look.answer.Position
	read, proofs := evidence.judgement(stream, position)
	walk, _ := m.expiryWalkOf(stream.StreamID)
	err = m.cfg.known.UpdateExpiry(ctx, sessionID, func(record *session.KnownSession, _ uint64) error {
		registration = nil
		if record.Expiry == nil {
			record.Expiry = &session.KnownExpiry{StreamID: stream.StreamID}
		}
		written := make([]session.ExpiryProof, len(proofs))
		for i, proof := range proofs {
			read.Proof = proof
			written[i] = m.writtenExpiry(read).Proof
		}
		record.Expiry.ReconcileEach(read, written)
		record.Expiry.KeepSettled(session.ExpirySettled{StreamID: stream.StreamID, FirstSequence: max(stream.First, walk.Through+1), Sequence: position.Floor})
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
	// The cache lacks a damaged record too, so only a record that it holds shows that nothing answered is owed.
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
