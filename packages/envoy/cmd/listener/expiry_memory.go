package main

import (
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
)

type relayExpiry struct {
	streamID  string
	from      uint64
	progress  session.ExpiryProgress
	startedAt time.Time
	taken     bool
	answered  session.ExpiryCandidate
}

func expiryPositionOf(p bus.SessionPosition) session.ExpiryPosition {
	return session.ExpiryPosition{Stream: p.Stream, Consumer: p.Consumer, Floor: p.Floor, FloorConsumer: p.FloorConsumer, At: p.At}
}

// expiryStartOf is the position that a relay starts at. A consumer that the restart made has delivered nothing, and the
// one before it speaks for the mail before the new one's start.
func expiryStartOf(start bus.SessionConsumerStart) bus.SessionPosition {
	position := start.Position
	if start.Created {
		position.Stream, position.Consumer, position.FloorConsumer = 0, 0, 0
	}
	if position.At.IsZero() {
		position.Start, position.Floor = start.StartSeq, start.AckFloor
	}
	return position
}

func (record *relayRecord) startExpiryLocked(start bus.SessionConsumerStart, now time.Time) {
	position := expiryStartOf(start)
	from := position.Start
	if held := record.expiry; held.streamID == start.StreamID && !record.generation.IsZero() && start.PriorCreated.Equal(record.generation) {
		from = min(from, held.from)
	}
	record.expiry = relayExpiry{streamID: start.StreamID, from: from, startedAt: now}
	record.expiry.progress.Start(from, expiryPositionOf(position))
}

func (m *sessionRelays) takeExpiry(run *relayRun, streamID string, msg bus.SessionMessage) {
	if m.cfg.known == nil {
		return
	}
	stored := bus.StoredMessage{Sequence: msg.StreamSeq, Subject: msg.Subject, Time: msg.StoredAt, Data: msg.Data,
		Keep: bus.KeepOf(msg.Subject, msg.Header), TTL: msg.Header.Get(nats.MsgTTLHdr)}
	message := m.expiryCandidate(run.sessionID, streamID, stored)
	untold := m.expiryNeverTold(stored, time.Duration(m.expiry.maxAge.Load()))
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	record := run.relay
	if record == nil || record.ended || record.expiry.streamID != streamID {
		return
	}
	record.expiry.taken = true
	record.expiry.progress.Take(message, msg.ConsumerSeq)
	if untold {
		record.expiry.progress.Answer(msg.StreamSeq)
	}
}

func (m *sessionRelays) expirySettled(sessionID string, key session.ExpiryKey) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	for record := range m.expiryRecordsLocked(sessionID, key.StreamID) {
		record.expiry.progress.Answer(key.Sequence)
	}
}

func (m *sessionRelays) expiryRecordsLocked(sessionID, streamID string) func(yield func(*relayRecord) bool) {
	return func(yield func(*relayRecord) bool) {
		for record := range m.records {
			if record.sessionID == sessionID && !record.ended && record.expiry.streamID == streamID && !yield(record) {
				return
			}
		}
	}
}

// expiryStarting reports whether sessionID's relay here still has to get its first message, or to ask for it. The server
// answers a question about the consumer only once its search for that message has ended, so one that is asked now holds
// the message back. A session with no waiting mail counts as started after one cycle.
func (m *sessionRelays) expiryStarting(sessionID string) bool {
	if m.delivery.inFlight(sessionID) != nil {
		return true
	}
	if started, relayed := m.expiryStarted(sessionID); relayed {
		return !started
	}
	entry, state := m.sessions.Lookup(sessionID)
	return m.owned.Load() && state == session.Live && entry.MachineID == m.machineID
}

func (m *sessionRelays) expiryStarted(sessionID string) (started, relayed bool) {
	now := m.clk().Now()
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	for record := range m.records {
		if record.sessionID == sessionID && !record.ended {
			return record.expiry.taken || now.Sub(record.expiry.startedAt) >= listenerPresenceInterval, true
		}
	}
	return false, false
}

// expiryOld is the age from which on a message counts as old. The walk records a message at two thirds of the stream's
// max_age, so a set closes on what is younger than that by an hour of 72, which covers a listener whose clock is wrong.
func expiryOld(now time.Time, maxAge time.Duration) time.Time {
	return now.Add(-(maxAge/3*2 - maxAge/72))
}

type expiryMark struct {
	streamID string
	last     uint64
	at       time.Time
}

// noteExpiryLast keeps the stream's last sequence of up to half a max_age ago: each message after it is younger.
func (m *sessionRelays) noteExpiryLast(stream bus.ExpiryStreamState, now time.Time) {
	m.expiry.maxAge.Store(int64(stream.MaxAge))
	next := expiryMark{streamID: stream.StreamID, last: stream.Last, at: now}
	held := m.expiry.marks.Load()
	switch {
	case held == nil || held[1].streamID != stream.StreamID || !held[1].at.After(expiryOld(now, stream.MaxAge)) || held[1].at.After(now):
		m.expiry.marks.Store(&[2]expiryMark{next, next})
	case now.Sub(held[1].at) >= stream.MaxAge/4:
		m.expiry.marks.Store(&[2]expiryMark{held[1], next})
	}
}

func (m *sessionRelays) expiryYoung(streamID string, old time.Time) uint64 {
	held := m.expiry.marks.Load()
	if held == nil {
		return 0
	}
	for _, mark := range held {
		if mark.streamID == streamID && mark.at.After(old) {
			return mark.last
		}
	}
	return 0
}

// expiryReadOf is what the listener knows of sessionID for a judgement of its record. The stream was read after
// position, which is nil where the consumer was not asked.
func (m *sessionRelays) expiryReadOf(sessionID string, stream bus.ExpiryStreamState, position *bus.SessionPosition) session.ExpiryRead {
	now := m.clk().Now()
	old := expiryOld(now, stream.MaxAge)
	read := session.ExpiryRead{
		StreamID: stream.StreamID, First: max(stream.First, 1), FirstAt: stream.FirstTime.UnixMilli(), MaxAge: stream.MaxAge,
		Now: now, Answered: m.answeredExpiry(sessionID, stream.StreamID),
	}
	young := m.expiryYoung(stream.StreamID, old)
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	for record := range m.expiryRecordsLocked(sessionID, stream.StreamID) {
		read.Unanswered = record.expiry.progress.Unanswered(old)
		if position != nil {
			read.Proof = record.expiry.progress.Judge(expiryPositionOf(*position), young, old)
		}
		return read
	}
	if position != nil {
		var progress session.ExpiryProgress
		progress.Start(position.Start, expiryPositionOf(*position))
		read.Proof = progress.Judge(expiryPositionOf(*position), young, old)
	}
	return read
}

func (m *sessionRelays) expiryGone(sessionID string, read session.ExpiryRead) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	for record := range m.expiryRecordsLocked(sessionID, read.StreamID) {
		record.expiry.progress.Lose(read.First)
	}
}

func (record *relayRecord) expiryAnsweredLocked(key session.ExpiryKey) {
	if record != nil && record.expiry.streamID == key.StreamID {
		if message, waited := record.expiry.progress.Answer(key.Sequence); waited {
			record.expiry.answered = message
		}
	}
}

// lastOldAnswerLocked reports whether the message under key was old and no other old one waits for its answer.
func (m *sessionRelays) lastOldAnswerLocked(sessionID string, key session.ExpiryKey) bool {
	old := expiryOld(m.clk().Now(), time.Duration(m.expiry.maxAge.Load()))
	for record := range m.expiryRecordsLocked(sessionID, key.StreamID) {
		answered := record.expiry.answered
		return answered.Key() == key && answered.StoredAt <= old.UnixMilli() && len(record.expiry.progress.Unanswered(old)) == 0
	}
	return false
}
