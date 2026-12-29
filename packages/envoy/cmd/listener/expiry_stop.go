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
	settled   map[string]*stopSettled
}

type stopSettled struct {
	answered, withheld []*seqRanges
}

func (s *stopSettled) contains(seq uint64) bool {
	holds := func(ranges *seqRanges) bool { return ranges.contains(seq) }
	return slices.ContainsFunc(s.answered, holds) || slices.ContainsFunc(s.withheld, holds)
}

func (s *stopSettled) empty() bool {
	some := func(ranges *seqRanges) bool { return len(*ranges) != 0 }
	return !slices.ContainsFunc(s.answered, some) && !slices.ContainsFunc(s.withheld, some)
}

func (m *sessionRelays) watchStop(sessionID string) *stopEvidence {
	if m == nil {
		return nil
	}
	e := &stopEvidence{
		relays: m, sessionID: sessionID,
		progress: map[string][]*session.ExpiryProgress{}, settled: map[string]*stopSettled{},
	}
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	for record := range m.records {
		if record.sessionID != sessionID {
			continue
		}
		e.startedLocked(record)
		for streamID, done := range record.done {
			settled, answered, withheld := e.settledOn(streamID), slices.Clone(done.answered), slices.Clone(done.withheld)
			settled.answered, settled.withheld = append(settled.answered, &answered), append(settled.withheld, &withheld)
		}
	}
	if m.stops == nil {
		m.stops = map[string][]*stopEvidence{}
	}
	m.stops[sessionID] = append(m.stops[sessionID], e)
	return e
}

func (e *stopEvidence) settledOn(streamID string) *stopSettled {
	if e.settled[streamID] == nil {
		e.settled[streamID] = &stopSettled{answered: []*seqRanges{{}}, withheld: []*seqRanges{{}}}
	}
	return e.settled[streamID]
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

func (m *sessionRelays) tellStopsLocked(sessionID string, key session.ExpiryKey, withheld bool) {
	for _, stop := range m.stops[sessionID] {
		settled := stop.settledOn(key.StreamID)
		if withheld {
			settled.withheld[0].add(key.Sequence)
		} else {
			settled.answered[0].add(key.Sequence)
		}
	}
}

func (e *stopEvidence) hasAnswered(key session.ExpiryKey) bool {
	e.relays.framesMu.Lock()
	defer e.relays.framesMu.Unlock()
	settled := e.settled[key.StreamID]
	return settled != nil && settled.contains(key.Sequence)
}

func (e *stopEvidence) heardNoAnswer() bool {
	e.relays.framesMu.Lock()
	defer e.relays.framesMu.Unlock()
	for _, settled := range e.settled {
		if !settled.empty() {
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
