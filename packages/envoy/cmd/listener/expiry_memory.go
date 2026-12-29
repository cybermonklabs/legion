package main

import (
	"context"
	"errors"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
)

// relayExpiry is what a relay's record keeps for the expiry judgement since the relay last started. front outlives a
// start: the judgement of the start whose first frame carried it can still go on. So does unshown, the last delivery of
// each message that was withheld from the session: a start that puts messages back in the stream's order goes on with
// what the pull before it withheld.
type relayExpiry struct {
	streamID  string
	progress  *session.ExpiryProgress
	startedAt time.Time
	taken     bool
	pull      *bus.SessionPull
	answered  session.ExpiryCandidate
	unshown   map[uint64]session.ExpiryDelivery
	front     frontFrame
}

// frontFrame is the front gap that a frame carried, and whether the session has answered a message since.
type frontFrame struct {
	key      session.ExpiryKey
	answered bool
}

func (record *relayRecord) startExpiryLocked(start bus.SessionConsumerStart, now time.Time) {
	next := relayExpiry{
		streamID: start.StreamID, startedAt: now, front: record.expiry.front,
		progress: session.StartExpiryProgress(start.ExpiryPosition(), start.PriorCreated, record.expiry.progress),
	}
	if record.expiry.streamID == start.StreamID {
		next.unshown = record.expiry.unshown
	}
	record.expiry = next
}

func (m *sessionRelays) expiryPulls(run *relayRun, pull *bus.SessionPull) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	if run.relay != nil {
		run.relay.expiry.pull = pull
	}
}

// expiryLook is how far the consumer of sessionID's relay here has looked, by its pull's last heartbeat.
func (m *sessionRelays) expiryLook(sessionID, streamID string) bus.SessionLook {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	for record := range m.expiryRecordsLocked(sessionID, streamID) {
		if record.expiry.pull != nil {
			return record.expiry.pull.Looked()
		}
	}
	return bus.SessionLook{}
}

func (m *sessionRelays) frontFramed(run *relayRun, key session.ExpiryKey) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	if run.relay != nil {
		run.relay.expiry.front = frontFrame{key: key}
	}
}

func (m *sessionRelays) frontAnswered(sessionID string, key session.ExpiryKey) bool {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	for record := range m.records {
		if front := record.expiry.front; record.sessionID == sessionID && front.key == key && front.answered {
			return true
		}
	}
	return false
}

// shownMail is a message that a relay is about to show, as one whose loss the session is told of. Its Shown names this
// delivery where the message can have been handed out before. due says that the session's record has to hold that mark
// before the message is shown.
type shownMail struct {
	session.ExpiryCandidate
	due bool
}

// takeExpiry notes that the relay has taken msg, which again says can have been handed out before. A late word about
// that delivery can end the consumer's wait for the message, so it is due a mark. A message that waited here already is
// not: this relay knows its earlier deliveries. One that this relay withheld is, since that word ended its wait. An
// earlier consumer can also have handed out mail from before this one was made, which is for oweShown to judge.
func (m *sessionRelays) takeExpiry(run *relayRun, streamID string, msg bus.SessionMessage, again bool) shownMail {
	if m.cfg.known == nil {
		return shownMail{}
	}
	stored := bus.StoredMessage{Sequence: msg.StreamSeq, Subject: msg.Subject, Time: msg.StoredAt, Data: msg.Data,
		Keep: bus.KeepOf(msg.Subject, msg.Header), TTL: msg.Header.Get(nats.MsgTTLHdr)}
	message := m.expiryCandidate(run.sessionID, streamID, stored)
	untold := m.expiryNeverTold(stored, time.Duration(m.expiry.maxAge.Load()))
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	record := run.relay
	if record == nil || record.ended || record.expiry.streamID != streamID {
		return shownMail{}
	}
	progress := record.expiry.progress
	_, withheld := record.expiry.unshown[msg.StreamSeq]
	marks := !progress.Waits(msg.StreamSeq) && (again || withheld)
	delete(record.expiry.unshown, msg.StreamSeq)
	record.expiry.taken = true
	progress.Take(message, msg.ConsumerSeq)
	if untold {
		progress.Answer(msg.StreamSeq)
		return shownMail{}
	}
	if marks {
		progress.SetMark(msg.StreamSeq, session.ExpiryMarkDue)
	}
	delivery, mark := progress.Delivery(msg.ConsumerSeq), progress.Mark(msg.StreamSeq)
	due := mark == session.ExpiryMarkDue
	if due || mark == session.ExpiryMarkNone && !msg.StoredAt.After(delivery.Created) {
		message.Shown = &delivery
	}
	return shownMail{ExpiryCandidate: message, due: due}
}

func (m *sessionRelays) expiryMarked(run *relayRun, streamID string, mail []shownMail) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	if run.relay == nil || run.relay.expiry.streamID != streamID {
		return
	}
	for _, shown := range mail {
		if shown.Shown != nil {
			run.relay.expiry.progress.SetMark(shown.Sequence, session.ExpiryMarkWritten)
		}
	}
}

// handedOutBefore reports whether the message under key, stored at storedAt, can have been handed out before its last
// delivery here. It can have been where no relay runs here to tell.
func (m *sessionRelays) handedOutBefore(sessionID string, key session.ExpiryKey, storedAt time.Time) bool {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	for record := range m.expiryRecordsLocked(sessionID, key.StreamID) {
		return record.expiry.progress.HandedOutBefore(key.Sequence, storedAt)
	}
	return true
}

// expiryWithheld notes that the listener does not show the session the message that its relay took as the consumer's
// delivery with number, and returns that delivery. It notes nothing where the relay has taken the message again since.
func (m *sessionRelays) expiryWithheld(sessionID string, key session.ExpiryKey, number uint64) (delivery session.ExpiryDelivery, last bool) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	for record := range m.expiryRecordsLocked(sessionID, key.StreamID) {
		delivery = record.expiry.progress.Delivery(number)
		return delivery, m.unshownLocked(record, key, delivery)
	}
	return session.ExpiryDelivery{}, true
}

func (m *sessionRelays) unshownLocked(record *relayRecord, key session.ExpiryKey, delivery session.ExpiryDelivery) (last bool) {
	if record.expiry.progress.TakenAfter(key.Sequence, delivery) {
		return false
	}
	if record.expiry.unshown == nil {
		record.expiry.unshown = map[uint64]session.ExpiryDelivery{}
	}
	record.expiry.unshown[key.Sequence] = delivery
	record.expiry.letGo(key)
	if !record.ended {
		m.floorPassedLocked(record, relayIdentityKey{streamID: key.StreamID, seq: key.Sequence})
		m.floorReadDueLocked(record, key.StreamID, len(record.expiry.unshown))
	}
	return true
}

func (e *relayExpiry) letGo(key session.ExpiryKey) {
	if message, waited := e.progress.Answer(key.Sequence); waited {
		e.answered = message
	}
}

// settledMail is what one session has answered, for as long as a judgement can need it (dropSettledLocked).
type settledMail struct {
	streamID string
	answered seqRanges
}

func (m *sessionRelays) settledMailLocked(sessionID, streamID string) *settledMail {
	held := m.settledMail[sessionID]
	if held == nil || held.streamID != streamID {
		held = &settledMail{streamID: streamID}
		if m.settledMail == nil {
			m.settledMail = map[string]*settledMail{}
		}
		m.settledMail[sessionID] = held
	}
	return held
}

// answeredExpiry reports of a message of the stream at streamID whether sessionID has answered it here, or its relay
// here has withheld it and no relay has marked it as shown again since.
func (m *sessionRelays) answeredExpiry(sessionID, streamID string) func(message session.ExpiryCandidate) bool {
	var answered seqRanges
	unshown := map[uint64]session.ExpiryDelivery{}
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	if held := m.settledMail[sessionID]; held != nil && held.streamID == streamID {
		answered = slices.Clone(held.answered)
	}
	for record := range m.expiryRecordsLocked(sessionID, streamID) {
		maps.Copy(unshown, record.expiry.unshown)
	}
	return func(message session.ExpiryCandidate) bool {
		delivery, withheld := unshown[message.Sequence]
		return answered.contains(message.Sequence) || withheld && !message.ShownAfter(delivery)
	}
}

func (m *sessionRelays) expiryOwedThrough(sessionID, streamID string, floor uint64) []uint64 {
	var owed []uint64
	if record, known := m.cfg.known.Get(sessionID); known && record.Expiry != nil {
		for _, message := range record.Expiry.Owed {
			if message.StreamID == streamID && message.Sequence <= floor {
				owed = append(owed, message.Sequence)
			}
		}
	}
	return owed
}

// dropSettledLocked lets go of the answers through floor. It keeps those to messages that the session's record still
// owes, since their write can have failed.
func (m *sessionRelays) dropSettledLocked(sessionID string, floor uint64) {
	held := m.settledMail[sessionID]
	if held == nil {
		return
	}
	owed := slices.DeleteFunc(m.expiryOwedThrough(sessionID, held.streamID, floor), func(sequence uint64) bool { return !held.answered.contains(sequence) })
	held.answered.dropThrough(floor)
	for _, sequence := range owed {
		held.answered.add(sequence)
	}
	if len(held.answered) == 0 {
		delete(m.settledMail, sessionID)
	}
}

func (m *sessionRelays) dropPassedLocked(record *relayRecord, floor uint64) {
	m.dropSettledLocked(record.sessionID, floor)
	if len(record.expiry.unshown) > 0 {
		owed := m.expiryOwedThrough(record.sessionID, record.expiry.streamID, floor)
		maps.DeleteFunc(record.expiry.unshown, func(sequence uint64, _ session.ExpiryDelivery) bool {
			return sequence <= floor && !slices.Contains(owed, sequence)
		})
	}
}

// pruneSettled lets go of the answers of each session that has no relay here any more, except those that its record
// still owes. A record that this listener cannot read now says nothing of that.
func (m *sessionRelays) pruneSettled() {
	if !m.cfg.known.Opened() {
		return
	}
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	relayed := map[string]bool{}
	for record := range m.records {
		relayed[record.sessionID] = true
	}
	for sessionID := range m.settledMail {
		if !relayed[sessionID] {
			m.dropSettledLocked(sessionID, math.MaxUint64)
		}
	}
}

// forgetUnshown ends what run's relay withheld: once its pull is over the server can hand those messages to another
// listener.
func (m *sessionRelays) forgetUnshown(run *relayRun) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	if run.relay != nil {
		run.relay.expiry.unshown = nil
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

// expiryMark holds at by the wall clock alone: the monotonic one stands still while the machine sleeps, and mail grows
// old then.
type expiryMark struct {
	streamID string
	last     uint64
	at       time.Time
}

// noteExpiryLast keeps the stream's last sequence of up to half a max_age ago: each message after it is younger. now is
// no later than the read of stream.
func (m *sessionRelays) noteExpiryLast(stream bus.ExpiryStreamState, now time.Time) {
	m.expiry.maxAge.Store(int64(stream.MaxAge))
	next := expiryMark{streamID: stream.StreamID, last: stream.Last, at: now.Round(0)}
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

// expiryLook is where a session's consumer stood and what the stream held, read in that order. It has no answer for a
// session with no consumer, or where the consumer was not asked.
type expiryLook struct {
	stream bus.ExpiryStreamState
	answer *session.ExpiryAnswer
}

func (m *sessionRelays) expiryRelay(sessionID, streamID string) *session.ExpiryProgress {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	for record := range m.expiryRecordsLocked(sessionID, streamID) {
		return record.expiry.progress
	}
	return nil
}

// lookAtExpiry asks where the consumer of each session stands, and reads the stream only after the last answer. The
// other way round a message that expired between the two reads would count as read. The stream is the one at streamID
// before the questions and after them.
func (m *sessionRelays) lookAtExpiry(ctx context.Context, streamID string, sessionIDs ...string) (looks []expiryLook, errs []error, err error) {
	looks, errs = make([]expiryLook, len(sessionIDs)), make([]error, len(sessionIDs))
	sideBySide(len(sessionIDs), func(i int) {
		// The relay first: a look of a later relay's pull goes with an answer that proves nothing (session.ExpiryAnswer).
		relay := m.expiryRelay(sessionIDs[i], streamID)
		look := m.expiryLook(sessionIDs[i], streamID)
		position, err := m.delivery.consumers.Position(ctx, streamID, sessionIDs[i])
		switch {
		case err == nil:
			looks[i].answer = &session.ExpiryAnswer{Position: position.After(look), Relay: relay}
		case !errors.Is(err, bus.ErrSessionConsumerNotFound):
			errs[i] = err
		}
	})
	stream, err := m.cfg.client.ExpiryStream(ctx)
	if err == nil && stream.StreamID != streamID {
		err = errExpiryStreamMoved
	}
	for i := range looks {
		looks[i].stream = stream
	}
	return looks, errs, err
}

// lookAtOneExpiry is lookAtExpiry for one session on the stream as it is now.
func (m *sessionRelays) lookAtOneExpiry(ctx context.Context, sessionID string) (expiryLook, error) {
	before, err := m.cfg.client.ExpiryStream(ctx)
	if err != nil {
		return expiryLook{}, err
	}
	looks, errs, err := m.lookAtExpiry(ctx, before.StreamID, sessionID)
	return looks[0], errors.Join(err, errs[0])
}

// relayRead is what the listener knows of a session, and the memory of its relay that this was read from.
type relayRead struct {
	session.ExpiryRead
	relay *session.ExpiryProgress
}

// expiryReadOf is what the listener knows of sessionID for a judgement of its record.
func (m *sessionRelays) expiryReadOf(sessionID string, look expiryLook) relayRead {
	stream, now := look.stream, m.clk().Now()
	old := expiryOld(now, stream.MaxAge)
	read := relayRead{ExpiryRead: session.ExpiryRead{
		StreamID: stream.StreamID, First: max(stream.First, 1), FirstAt: stream.FirstTime.UnixMilli(), MaxAge: stream.MaxAge, Now: now,
	}}
	young := m.expiryYoung(stream.StreamID, old)
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	for record := range m.expiryRecordsLocked(sessionID, stream.StreamID) {
		read.relay = record.expiry.progress
		read.Unanswered = read.relay.Unanswered(old)
		break
	}
	if look.answer != nil {
		answer := *look.answer
		answer.First = read.First
		read.Proof = answer.Prove(read.relay, young, old)
	}
	return read
}

// writtenExpiry is read as it may be written now, at one try of the write: it names only messages that still wait. It
// does not say that the session has caught up where the walk has passed a message that read counts as young, unless the
// session has answered all that the walk has passed. The walk of a listener whose clock runs ahead records an earlier
// message for that one too, and once the session answers the earlier one, the open set alone stands for the other.
func (m *sessionRelays) writtenExpiry(sessionID string, read relayRead) session.ExpiryRead {
	written := read.WrittenAt(m.clk().Now())
	written.Answered = m.answeredExpiry(sessionID, read.StreamID)
	written.Unanswered = slices.DeleteFunc(m.stillUnanswered(sessionID, read), written.Answered)
	walk, placed := m.expiryWalkOf(read.StreamID)
	if placed && read.Proof.Through < walk.Through && time.UnixMilli(walk.PassedAt).After(expiryOld(read.Now, read.MaxAge)) {
		written.Proof.CaughtUp = false
	}
	return written
}

// stillUnanswered is what of read.Unanswered still waits in the relay's memory that read was taken from. A relay that
// has started again since takes each message that still waits once more, and records it itself.
func (m *sessionRelays) stillUnanswered(sessionID string, read relayRead) []session.ExpiryCandidate {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	for record := range m.expiryRecordsLocked(sessionID, read.StreamID) {
		if record.expiry.progress == read.relay {
			return slices.DeleteFunc(slices.Clone(read.Unanswered), func(message session.ExpiryCandidate) bool { return !read.relay.Waits(message.Sequence) })
		}
	}
	return nil
}

func (m *sessionRelays) expiryWaits(sessionID string, read relayRead, sequence uint64) bool {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	waits := read.relay.Waits(sequence)
	for record := range m.expiryRecordsLocked(sessionID, read.StreamID) {
		waits = waits || record.expiry.progress.Waits(sequence)
	}
	return waits
}

func (m *sessionRelays) expiryGone(sessionID string, read relayRead) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	for record := range m.expiryRecordsLocked(sessionID, read.StreamID) {
		record.expiry.progress.Lose(read.First)
	}
}

// expiryAnsweredLocked notes the answer that came for the message under key: the session's own, or, where withheld names
// a delivery, the host's word that it did not show the session that delivery. It notes no such word, and reports false,
// where the relay has taken the message again since.
func (m *sessionRelays) expiryAnsweredLocked(record *relayRecord, key session.ExpiryKey, withheld *session.ExpiryDelivery) bool {
	if record == nil || record.expiry.streamID != key.StreamID {
		return true
	}
	if withheld != nil {
		if !m.unshownLocked(record, key, *withheld) {
			return false
		}
	} else {
		m.settledMailLocked(record.sessionID, key.StreamID).answered.add(key.Sequence)
		record.expiry.letGo(key)
		for relay := range m.expiryRecordsLocked(record.sessionID, key.StreamID) {
			relay.expiry.letGo(key)
		}
	}
	record.expiry.front.answered = true
	return true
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
