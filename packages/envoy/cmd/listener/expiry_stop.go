package main

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
)

type stopEvidence struct {
	relays    *sessionRelays
	sessionID string
	progress  map[string][]*session.ExpiryProgress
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
	if record.expiry.progress != nil {
		e.progress[record.expiry.streamID] = append(e.progress[record.expiry.streamID], record.expiry.progress)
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

func (m *sessionRelays) runningExpiry(sessionID string) *session.ExpiryProgress {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	for record := range m.records {
		if record.sessionID == sessionID && !record.ending && !relayEndedBy(relayCancelReason(record.owner.endedFor.Load())) {
			return record.expiry.progress
		}
	}
	return nil
}

func (e *stopEvidence) reads(stream bus.ExpiryStreamState, position bus.SessionPosition, running *session.ExpiryProgress) []session.ExpiryRead {
	read := e.relays.expiryReadOf(e.sessionID, expiryLook{stream: stream})
	old := expiryOld(read.Now, read.MaxAge)
	young := e.relays.expiryYoung(read.StreamID, old)
	read.Unanswered = nil
	read.Answered = func(sequence uint64) bool {
		return e.hasAnswered(session.ExpiryKey{StreamID: stream.StreamID, Sequence: sequence})
	}
	e.relays.framesMu.Lock()
	defer e.relays.framesMu.Unlock()
	alone := session.StartExpiryProgress(position, time.Time{}, nil)
	if running != nil {
		for _, message := range running.Unanswered(read.Now) {
			if message.StreamID == stream.StreamID {
				alone.Take(message, 0)
			}
		}
	}
	proofs := []session.ExpiryProof{session.ExpiryAnswer{Position: position, Relay: alone}.Prove(alone, young, old)}
	for _, relay := range e.progress[stream.StreamID] {
		read.Unanswered = append(read.Unanswered, relay.Unanswered(old)...)
		proofs = append(proofs, session.ExpiryAnswer{Position: position, Relay: relay}.Prove(relay, young, old))
	}
	reads := make([]session.ExpiryRead, len(proofs))
	for i, proof := range proofs {
		reads[i] = read
		reads[i].Proof = proof
	}
	return reads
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
	running := m.runningExpiry(sessionID)
	look, err := m.lookAtOneExpiry(ctx, sessionID)
	if err != nil || look.answer == nil {
		return nil, err
	}
	stream, position := look.stream, look.answer.Position
	reads := evidence.reads(stream, position, running)
	walk, _ := m.expiryWalkOf(stream.StreamID)
	err = m.updateExpiry(ctx, sessionID, func(record *session.KnownSession, _ uint64) error {
		registration = nil
		if record.Expiry == nil {
			record.Expiry = &session.KnownExpiry{StreamID: stream.StreamID}
		}
		written := make([]session.ExpiryRead, len(reads))
		for i, read := range reads {
			written[i] = m.writtenExpiry(read)
		}
		record.Expiry.ReconcileEach(written)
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
	answered := func(owed session.ExpiryCandidate) bool { return evidence.hasAnswered(owed.Key()) }
	if record, _ := m.cfg.known.Get(sessionID); record.Expiry == nil || !slices.ContainsFunc(record.Expiry.Owed, answered) {
		return nil
	}
	return m.updateExpiry(ctx, sessionID, func(record *session.KnownSession, _ uint64) error {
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
