package main

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/session"
)

// relayExpiry is what a relay's record keeps for the expiry judgement since the relay last started. front and reported
// outlive a start: the judgement of the start whose first frame carried front can still go on, and so can the answer of
// a registration from before the starts that made reported.
type relayExpiry struct {
	streamID  string
	progress  *session.ExpiryProgress
	startedAt time.Time
	taken     bool
	pull      *bus.SessionPull
	answered  session.ExpiryCandidate
	front     frontFrame
	reported  []frontReport
}

// frontFrame is the front gap that a frame carried, and whether the session has answered a message since.
type frontFrame struct {
	key      session.ExpiryKey
	answered bool
}

type frontReport struct {
	key session.ExpiryKey
	at  uint64
}

func (record *relayRecord) startExpiryLocked(start bus.SessionConsumerStart, now time.Time) {
	record.expiry = relayExpiry{
		streamID: start.StreamID, startedAt: now, front: record.expiry.front, reported: record.expiry.reported,
		progress: session.StartExpiryProgress(start.ExpiryPosition(), start.PriorCreated, record.expiry.progress),
	}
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

func (m *sessionRelays) frontReported(run *relayRun, key session.ExpiryKey, at uint64, held []session.ExpiryReport) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	if run.relay == nil {
		return
	}
	expiry := &run.relay.expiry
	expiry.reported = append(slices.DeleteFunc(expiry.reported, func(front frontReport) bool {
		return front.key == key || !slices.ContainsFunc(held, func(report session.ExpiryReport) bool { return report.Key == front.key })
	}), frontReport{key: key, at: at})
}

func (m *sessionRelays) frontsReportedAfter(sessionID string, heard uint64) []session.ExpiryKey {
	if heard == 0 {
		return nil
	}
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	var reported []session.ExpiryKey
	for record := range m.records {
		if record.sessionID != sessionID {
			continue
		}
		for _, front := range record.expiry.reported {
			if front.at > heard {
				reported = append(reported, front.key)
			}
		}
	}
	return reported
}

func (m *sessionRelays) takeExpiry(run *relayRun, streamID string, msg bus.SessionMessage, checked copyrules.StoredFrame, refusal string) {
	if unchecked := checked.Refusal(); unchecked != "" {
		refusal = unchecked
	}
	if m.cfg.known == nil {
		return
	}
	stored := bus.StoredMessage{Sequence: msg.StreamSeq, Subject: msg.Subject, Time: msg.StoredAt, Data: msg.Data,
		Keep: bus.KeepOf(msg.Subject, msg.Header), TTL: msg.Header.Get(nats.MsgTTLHdr)}
	message := session.ExpiryCandidate{StreamID: streamID, Sequence: msg.StreamSeq, StoredAt: msg.StoredAt.UnixMilli()}
	untold := refusal != ""
	if !untold {
		stored.Data = checked.Data()
		message = m.expiryCandidate(run.sessionID, streamID, stored, checked)
		untold = expiryNeverTold(stored, checked, time.Duration(m.expiry.maxAge.Load())) ||
			m.receiptStands(run, streamID, m.expiryReceiptSubject(checked), stored.Sequence)
	}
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

// leaveAnswersLocked keeps what the session has answered beyond what record holds of it, for as long as the session's
// record owes the message: the write that takes it off there can fail. A store that cannot serve does not say what that
// record owes, so until it does every answer is kept.
func (m *sessionRelays) leaveAnswersLocked(record *relayRecord) {
	if m.cfg.known != nil && !m.cfg.known.Opened() {
		for streamID, done := range record.done {
			for _, span := range done.answered {
				for sequence := span.first; sequence <= span.last; sequence++ {
					m.leaveAnswerLocked(record.sessionID, session.ExpiryKey{StreamID: streamID, Sequence: sequence}, m.doneRangesBound)
				}
			}
		}
		return
	}
	left := m.leftAnswers[record.sessionID]
	delete(m.leftAnswers, record.sessionID)
	known, _ := m.cfg.known.Get(record.sessionID)
	if known.Expiry == nil {
		return
	}
	for _, owed := range known.Expiry.Owed {
		key := owed.Key()
		done := record.done[key.StreamID]
		if done != nil && done.answered.contains(key.Sequence) || left[key.StreamID].contains(key.Sequence) {
			m.leaveAnswerLocked(record.sessionID, key, 0)
		}
	}
}

func (m *sessionRelays) leaveAnswerLocked(sessionID string, key session.ExpiryKey, bound int) {
	if m.leftAnswers == nil {
		m.leftAnswers = map[string]map[string]seqRanges{}
	}
	if m.leftAnswers[sessionID] == nil {
		m.leftAnswers[sessionID] = map[string]seqRanges{}
	}
	left := m.leftAnswers[sessionID][key.StreamID]
	left.addWithin(key.Sequence, bound)
	m.leftAnswers[sessionID][key.StreamID] = left
}

// takenElsewhere notes a message that the listener acknowledged with nothing left to show for it: it went to its role's
// lane, or it is a copy of a message that is gone.
func (m *sessionRelays) takenElsewhere(sessionID, streamID string, sequence uint64) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	for record := range m.expiryRecordsLocked(sessionID, streamID) {
		record.settledOn(streamID).taken.addWithin(sequence, m.doneRangesBound)
	}
}

// forgetWithheld is for the end of a relay's pull: another listener can show the session its withheld mail from then on.
func (m *sessionRelays) forgetWithheld(run *relayRun) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	if run.relay == nil {
		return
	}
	for _, done := range run.relay.done {
		done.withheld, done.taken = nil, nil
	}
}

func (m *sessionRelays) repeatAnswered(sessionID string, key session.ExpiryKey) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	m.answeredLocked(sessionID, key, slices.Collect(m.expiryRecordsLocked(sessionID, key.StreamID))...)
}

func (m *sessionRelays) expiryWaits(sessionID string, key session.ExpiryKey) bool {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	for record := range m.expiryRecordsLocked(sessionID, key.StreamID) {
		if record.expiry.progress.Waits(key.Sequence) {
			return true
		}
	}
	return false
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
	return m.expiryRelayLocked(sessionID, streamID)
}

func (m *sessionRelays) expiryRelayLocked(sessionID, streamID string) *session.ExpiryProgress {
	var relay *session.ExpiryProgress
	for record := range m.expiryRecordsLocked(sessionID, streamID) {
		if relay == nil || !record.superseded {
			relay = record.expiry.progress
		}
	}
	return relay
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

// expiryReadOf is what the listener knows of sessionID for a judgement of its record.
func (m *sessionRelays) expiryReadOf(sessionID string, look expiryLook) session.ExpiryRead {
	stream, now := look.stream, m.clk().Now()
	old := expiryOld(now, stream.MaxAge)
	read := session.ExpiryRead{
		StreamID: stream.StreamID, First: max(stream.First, 1), FirstAt: stream.FirstTime.UnixMilli(), MaxAge: stream.MaxAge,
		Now: now, Answered: m.answeredExpiry(sessionID, stream.StreamID),
	}
	young := m.expiryYoung(stream.StreamID, old)
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	relay := m.expiryRelayLocked(sessionID, stream.StreamID)
	if relay != nil {
		read.Unanswered = relay.Unanswered(old)
	}
	if look.answer != nil {
		answer := *look.answer
		answer.First = read.First
		read.Proof = answer.Prove(relay, young, old)
	}
	return read
}

// writtenExpiry is read as it may be written now, at one try of the write: a message that the session has answered since
// waits no more. It does not say that the session has caught up where the walk has passed a message that read counts as
// young, unless the session has answered all that the walk has passed. The walk of a listener whose clock runs ahead
// records an earlier message for that one too, and once the session answers the earlier one, the open set alone stands
// for the other.
func (m *sessionRelays) writtenExpiry(sessionID string, read session.ExpiryRead) session.ExpiryRead {
	written := read.WrittenAt(m.clk().Now())
	written.Answered = m.settledExpiry(sessionID, read.StreamID, read.First)
	written.Unanswered = slices.DeleteFunc(slices.Clone(read.Unanswered), func(message session.ExpiryCandidate) bool {
		return written.Answered(message.Sequence)
	})
	walk, placed := m.expiryWalkOf(read.StreamID)
	if placed && read.Proof.Through < walk.Through && time.UnixMilli(walk.PassedAt).After(expiryOld(read.Now, read.MaxAge)) {
		written.Proof.CaughtUp = false
	}
	return written
}

func (m *sessionRelays) expiryGone(sessionID string, read session.ExpiryRead) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	for record := range m.expiryRecordsLocked(sessionID, read.StreamID) {
		record.expiry.progress.Lose(read.First)
	}
}

func (m *sessionRelays) expiryAnsweredLocked(record *relayRecord, key session.ExpiryKey, withheld bool) {
	if record == nil || key.Sequence == 0 {
		return
	}
	if !withheld {
		m.answeredLocked(record.sessionID, key, record)
	}
	if record.expiry.streamID == key.StreamID {
		record.expiry.front.answered = true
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
