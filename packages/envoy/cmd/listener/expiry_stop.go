package main

import (
	"context"
	"log/slog"
	"slices"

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

func (e *stopEvidence) hasAnswered(key session.ExpiryKey) bool {
	e.relays.framesMu.Lock()
	defer e.relays.framesMu.Unlock()
	return slices.ContainsFunc(e.answered[key.StreamID], func(answered seqRanges) bool { return answered.contains(key.Sequence) })
}

func (e *stopEvidence) heardNoAnswer() bool {
	e.relays.framesMu.Lock()
	defer e.relays.framesMu.Unlock()
	return len(e.answered) == 0
}

func (e *stopEvidence) judgement(look expiryLook) relayRead {
	read := e.relays.expiryReadOf(e.sessionID, look)
	e.relays.framesMu.Lock()
	defer e.relays.framesMu.Unlock()
	if e.last != nil && e.last.expiry.streamID == read.StreamID {
		old := expiryOld(read.Now, read.MaxAge)
		read.relay, read.stopped = e.last.expiry.progress, true
		read.Unanswered = append(read.Unanswered, read.relay.Unanswered(old, read.First)...)
		read.Proof = read.relay.Limit(read.Proof, read.First, old)
	}
	return read
}

func (m *sessionDelivery) keepSettledPosition(ctx context.Context, sessionID string, evidence *stopEvidence) {
	relays := m.expiryRelays()
	if relays == nil {
		return
	}
	if err := relays.judgeStop(ctx, sessionID, evidence); err != nil {
		m.logger.Warn("listener could not save a session's position before its consumer's delete; the session can be told of mail it had read",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
		return
	}
	m.settleLateAnswers(ctx, sessionID, evidence)
}

func (m *sessionRelays) judgeStop(ctx context.Context, sessionID string, evidence *stopEvidence) error {
	look, err := m.lookAtOneExpiry(ctx, sessionID)
	if err != nil || look.answer == nil {
		return err
	}
	read := evidence.judgement(look)
	first := look.answer.Position.Start
	if !read.Proof.At.IsZero() {
		first = read.Proof.From
	}
	walk, _ := m.expiryWalkOf(read.StreamID)
	err = m.cfg.known.UpdateExpiry(ctx, sessionID, func(record *session.KnownSession, _ uint64) error {
		if record.Expiry == nil {
			record.Expiry = &session.KnownExpiry{StreamID: read.StreamID}
		}
		record.Expiry.Reconcile(m.writtenExpiry(ctx, sessionID, read))
		record.Expiry.KeepSettled(session.ExpirySettled{StreamID: read.StreamID, FirstSequence: max(look.stream.First, walk.Through+1, first), Sequence: look.answer.Position.Floor})
		record.Expiry.Stop()
		return nil
	})
	if err == nil {
		m.expiryGone(sessionID, read)
	}
	return err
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
	if record, held := m.cfg.known.Get(sessionID); held && len(answeredOwed(record.Expiry, answered)) == 0 {
		return nil
	}
	return m.cfg.known.UpdateExpiry(ctx, sessionID, func(record *session.KnownSession, _ uint64) error {
		for _, key := range answeredOwed(record.Expiry, answered) {
			record.Expiry.TakeAnswered(key)
		}
		return nil
	})
}

func answeredOwed(expiry *session.KnownExpiry, answered func(owed session.ExpiryCandidate) bool) (keys []session.ExpiryKey) {
	for owed := range expiry.EachOwed() {
		if answered(owed) {
			keys = append(keys, owed.Key())
		}
	}
	return keys
}
