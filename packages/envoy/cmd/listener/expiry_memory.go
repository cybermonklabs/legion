package main

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/copyrules"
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
// not: this relay knows its earlier deliveries. One that this relay withheld is, since that word ended its wait, and so
// is one that it showed without its mark. An earlier consumer can also have handed out mail from before this one was
// made, which is for oweShown to judge.
func (m *sessionRelays) takeExpiry(run *relayRun, streamID string, msg bus.SessionMessage, checked copyrules.StoredFrame, refusal string, again bool) shownMail {
	if selectedControl == "everything" {
		return m.takeExpiryControlEverything(run, streamID, msg, checked, refusal, again)
	}
	if selectedControl == "inherited" {
		return m.takeExpiryControlInherited(run, streamID, msg, checked, refusal, again)
	}
	if selectedControl == "late-mark-is-not-due-again" {
		return m.takeExpiryControlLateMarkIsNotDueAgain(run, streamID, msg, checked, refusal, again)
	}
	if selectedControl == "remade" {
		return m.takeExpiryControlRemade(run, streamID, msg, checked, refusal, again)
	}
	if unchecked := checked.Refusal(); unchecked != "" {
		refusal = unchecked
	}
	if m.cfg.known == nil {
		return shownMail{}
	}
	stored := bus.StoredMessage{Sequence: msg.StreamSeq, Subject: msg.Subject, Time: msg.StoredAt, Data: msg.Data,
		Keep: bus.KeepOf(msg.Subject, msg.Header), TTL: msg.Header.Get(nats.MsgTTLHdr)}
	message := session.ExpiryCandidate{StreamID: streamID, Sequence: msg.StreamSeq, StoredAt: msg.StoredAt.UnixMilli()}
	untold := refusal != ""
	if !untold {
		stored.Data = checked.Data()
		message = m.expiryCandidate(run.sessionID, streamID, stored, checked)
		untold = expiryNeverTold(stored, checked, time.Duration(m.expiry.maxAge.Load())) ||
			m.receiptStands(run, streamID, m.expiryReceipt(checked, stored.Sequence))
	}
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
	if marks || progress.Mark(msg.StreamSeq) == session.ExpiryMarkLate {
		progress.SetMark(msg.StreamSeq, session.ExpiryMarkDue)
	}
	delivery, mark := progress.Delivery(msg.ConsumerSeq), progress.Mark(msg.StreamSeq)
	due := mark == session.ExpiryMarkDue
	if due || mark == session.ExpiryMarkNone && !msg.StoredAt.After(delivery.Created) {
		message.Shown = &delivery
	}
	return shownMail{ExpiryCandidate: message, due: due}
}

func (m *sessionRelays) expiryMarked(run *relayRun, streamID string, mail []shownMail, mark session.ExpiryMark) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	if run.relay == nil || run.relay.expiry.streamID != streamID {
		return
	}
	for _, shown := range mail {
		if shown.Shown != nil {
			run.relay.expiry.progress.SetMark(shown.Sequence, mark)
		}
	}
}

func (m *sessionRelays) lateMarkWrittenLocked(sessionID string, key session.ExpiryKey) {
	if selectedControl == "written-late-mark-stays-late" {
		m.lateMarkWrittenLockedControlWrittenLateMarkStaysLate(sessionID, key)
		return
	}
	for record := range m.expiryRecordsLocked(sessionID, key.StreamID) {
		if record.expiry.progress.Mark(key.Sequence) == session.ExpiryMarkLate {
			record.expiry.progress.SetMark(key.Sequence, session.ExpiryMarkWritten)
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
	if selectedControl == "taken" {
		return m.unshownLockedControlTaken(record, key, delivery)
	}
	if record.expiry.progress.TakenAfter(key.Sequence, delivery) {
		return false
	}
	if record.expiry.unshown == nil {
		record.expiry.unshown = map[uint64]session.ExpiryDelivery{}
	}
	if m.doneRangesBound == 0 || len(record.expiry.unshown) < m.doneRangesBound {
		record.expiry.unshown[key.Sequence] = delivery
	}
	record.expiry.letGo(key)
	return true
}

func (e *relayExpiry) letGo(key session.ExpiryKey) {
	if message, waited := e.progress.Answer(key.Sequence); waited {
		e.answered = message
	}
}

// heldRecord is sessionID's record, empty where the store holds none, and whether the store says so. A store whose bucket
// is missing says nothing. Lookup answers for it that there is no record, and an answer that a record still owes would
// then be let go.
func (m *sessionRelays) heldRecord(sessionID string) (record session.KnownSession, says bool) {
	if selectedControl == "missing-bucket-is-no-record" {
		return m.heldRecordControlMissingBucketIsNoRecord(sessionID)
	}
	if m.cfg.known == nil {
		return session.KnownSession{}, true
	}
	if !m.cfg.known.Opened() {
		return session.KnownSession{}, false
	}
	record, _, err := m.cfg.known.Lookup(sessionID)
	return record, err == nil
}

// dropPassedLocked lets go of what record holds of the stream through floor. The consumer's position settles that mail,
// but it says nothing of a message that has left the stream. So a taken one stays while the session's record owes it.
func (m *sessionRelays) dropPassedLocked(record *relayRecord, streamID string, floor uint64) {
	done := record.done[streamID]
	done.all.dropThrough(floor)
	done.answered.dropThrough(floor)
	done.withheld.dropThrough(floor)
	known, says := m.heldRecord(record.sessionID)
	if !says {
		return
	}
	var owed []uint64
	for message := range known.Expiry.EachOwed() {
		if message.StreamID == streamID && message.Sequence <= floor && done.taken.contains(message.Sequence) {
			owed = append(owed, message.Sequence)
		}
	}
	done.taken.dropThrough(floor)
	for _, sequence := range owed {
		done.taken.add(sequence)
	}
	if record.expiry.streamID == streamID {
		maps.DeleteFunc(record.expiry.unshown, func(sequence uint64, _ session.ExpiryDelivery) bool {
			return sequence <= floor && !slices.Contains(owed, sequence)
		})
	}
}

// leaveAnswersLocked keeps what the session has answered beyond what record holds of it, for as long as the session's
// record owes the message: the write that takes it off there can fail. A store that cannot serve does not say what that
// record owes, so until it does every answer is kept, within the bound.
func (m *sessionRelays) leaveAnswersLocked(record *relayRecord) {
	left := m.leftAnswers[record.sessionID]
	known, says := m.heldRecord(record.sessionID)
	if !says {
		for streamID, done := range record.done {
			for _, answered := range done.answered {
				m.leaveAnswerLocked(record.sessionID, streamID, answered, m.doneRangesBound)
			}
		}
		return
	}
	delete(m.leftAnswers, record.sessionID)
	for owed := range known.Expiry.EachOwed() {
		done := record.done[owed.StreamID]
		if done != nil && done.answered.contains(owed.Sequence) || left[owed.StreamID].contains(owed.Sequence) {
			m.leaveAnswerLocked(record.sessionID, owed.StreamID, seqRange{first: owed.Sequence, last: owed.Sequence}, 0)
		}
	}
}

func (m *sessionRelays) leaveAnswerLocked(sessionID, streamID string, answered seqRange, bound int) {
	if m.leftAnswers == nil {
		m.leftAnswers = map[string]map[string]seqRanges{}
	}
	if m.leftAnswers[sessionID] == nil {
		m.leftAnswers[sessionID] = map[string]seqRanges{}
	}
	left := m.leftAnswers[sessionID][streamID]
	left.join(answered, bound)
	m.leftAnswers[sessionID][streamID] = left
}

// pruneLeftAnswers lets go of the answers of each session that has no relay here any more, except those that its record
// still owes. An answer that comes after its relay's end is kept before the record can say whether it is owed: a
// judgement that did not know of it can still be on its way to the record.
func (m *sessionRelays) pruneLeftAnswers() {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	relayed := map[string]bool{}
	for record := range m.records {
		relayed[record.sessionID] = true
	}
	for _, sessionID := range slices.Collect(maps.Keys(m.leftAnswers)) {
		if !relayed[sessionID] {
			m.leaveAnswersLocked(&relayRecord{sessionID: sessionID})
		}
	}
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
	run.relay.expiry.unshown = nil
}

func (m *sessionRelays) repeatAnswered(sessionID string, key session.ExpiryKey) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	m.answeredLocked(sessionID, key, slices.Collect(m.expiryRecordsLocked(sessionID, key.StreamID))...)
}

// expiryWaits reports whether the message under key waits for its answer in a relay of sessionID here, or in one of
// relays.
func (m *sessionRelays) expiryWaits(sessionID string, key session.ExpiryKey, relays ...*session.ExpiryProgress) bool {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	return m.expiryWaitsLocked(sessionID, key, relays...)
}

func (m *sessionRelays) expiryWaitsLocked(sessionID string, key session.ExpiryKey, relays ...*session.ExpiryProgress) bool {
	for record := range m.expiryRecordsLocked(sessionID, key.StreamID) {
		if record.expiry.progress.Waits(key.Sequence) {
			return true
		}
	}
	return slices.ContainsFunc(relays, func(relay *session.ExpiryProgress) bool { return relay.Waits(key.Sequence) })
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

// relayRead is what the listener knows of a session, and the memory of its relay that this was read from. stopped says
// that the session stops, so that no relay takes what waits in that memory once more.
type relayRead struct {
	session.ExpiryRead
	relay   *session.ExpiryProgress
	stopped bool
}

// expiryReadOf is what the listener knows of sessionID for a judgement of its record.
func (m *sessionRelays) expiryReadOf(sessionID string, look expiryLook) relayRead {
	stream, now := look.stream, m.clk().Now()
	old := expiryOld(now, stream.MaxAge)
	read := relayRead{ExpiryRead: session.ExpiryRead{
		StreamID: stream.StreamID, First: max(stream.First, 1), FirstAt: stream.FirstTime.UnixMilli(), MaxAge: stream.MaxAge, Now: now,
	}}
	if walk, placed := m.expiryWalkOf(stream.StreamID); placed && !walk.EarlyDrop {
		read.NotedFrom = walk.NotedFrom
	}
	young := m.expiryYoung(stream.StreamID, old)
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	read.relay = m.expiryRelayLocked(sessionID, stream.StreamID)
	if read.relay != nil {
		read.Unanswered = read.relay.Unanswered(old, read.First)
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
func (m *sessionRelays) writtenExpiry(ctx context.Context, sessionID string, read relayRead) session.ExpiryRead {
	if selectedControl == "judged" {
		return m.writtenExpiryControlJudged(ctx, sessionID, read)
	}
	if selectedControl == "judgement-names-what-waited" {
		return m.writtenExpiryControlJudgementNamesWhatWaited(ctx, sessionID, read)
	}
	if selectedControl == "neither-check" {
		return m.writtenExpiryControlNeitherCheck(ctx, sessionID, read)
	}
	if selectedControl == "no-walk-check" {
		return m.writtenExpiryControlNoWalkCheck(ctx, sessionID, read)
	}
	written := read.WrittenAt(m.clk().Now())
	written.StoredFrom = func(sequence uint64) int64 { return m.expiryStoredFrom(ctx, read.StreamID, sequence) }
	written.Answered = m.settledExpiry(sessionID, read.StreamID, read.First)
	written.Unanswered = slices.DeleteFunc(m.stillUnanswered(sessionID, read), written.Answered)
	walk, placed := m.expiryWalkOf(read.StreamID)
	if placed && read.Proof.Through < walk.Through && time.UnixMilli(walk.PassedAt).After(expiryOld(read.Now, read.MaxAge)) {
		written.Proof.CaughtUp = false
	}
	return written
}

// expiryStoredFrom is when the first message from sequence on was stored, and 0 where that is not known. The message at
// sequence can have left with the stream's front since the judgement read it, and the time of a later one would then
// carry a place past a loss that nobody was told of.
func (m *sessionRelays) expiryStoredFrom(ctx context.Context, streamID string, sequence uint64) int64 {
	if selectedControl == "another-stream-gives-the-time" {
		return m.expiryStoredFromControlAnotherStreamGivesTheTime(ctx, streamID, sequence)
	}
	if selectedControl == "front-may-pass-the-next" {
		return m.expiryStoredFromControlFrontMayPassTheNext(ctx, streamID, sequence)
	}
	if selectedControl == "next-time-may-take-long" {
		return m.expiryStoredFromControlNextTimeMayTakeLong(ctx, streamID, sequence)
	}
	ctx, cancel := clock.WithShownTimeout(m.clk(), ctx, expiryStoredFromWait)
	defer cancel()
	next, err := m.cfg.client.NextStoredMessage(ctx, ">", sequence)
	if err != nil {
		return 0
	}
	if next.Sequence != sequence {
		if stream, err := m.cfg.client.ExpiryStream(ctx); err != nil || stream.StreamID != streamID || stream.First > sequence {
			return 0
		}
	}
	return next.Time.UnixMilli()
}

// stillUnanswered is what of read.Unanswered still waits in the relay's memory that read was taken from. A relay that
// has started again since takes each message that still waits once more, and records it itself.
func (m *sessionRelays) stillUnanswered(sessionID string, read relayRead) []session.ExpiryCandidate {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	if !read.stopped && read.relay != m.expiryRelayLocked(sessionID, read.StreamID) {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(read.Unanswered), func(message session.ExpiryCandidate) bool {
		return !m.expiryWaitsLocked(sessionID, message.Key(), read.relay)
	})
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
	if record == nil || key.Sequence == 0 {
		return true
	}
	if withheld == nil {
		m.answeredLocked(record.sessionID, key, record)
	}
	if record.expiry.streamID != key.StreamID {
		return true
	}
	if withheld != nil {
		if !m.unshownLocked(record, key, *withheld) {
			return false
		}
	} else {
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
		return answered.Key() == key && answered.StoredAt <= old.UnixMilli() && len(record.expiry.progress.Unanswered(old, 0)) == 0
	}
	return false
}

func (m *sessionRelays) expiryStoredFromControlAnotherStreamGivesTheTime(ctx context.Context, streamID string, sequence uint64) int64 {
	ctx, cancel := clock.WithShownTimeout(m.clk(), ctx, expiryStoredFromWait)
	defer cancel()
	next, err := m.cfg.client.NextStoredMessage(ctx, ">", sequence)
	if err != nil {
		return 0
	}
	if next.Sequence != sequence {
		if stream, err := m.cfg.client.ExpiryStream(ctx); err != nil || stream.First > sequence {
			return 0
		}
	}
	return next.Time.UnixMilli()
}

func (m *sessionRelays) takeExpiryControlEverything(run *relayRun, streamID string, msg bus.SessionMessage, checked copyrules.StoredFrame, refusal string, again bool) shownMail {
	if unchecked := checked.Refusal(); unchecked != "" {
		refusal = unchecked
	}
	if m.cfg.known == nil {
		return shownMail{}
	}
	stored := bus.StoredMessage{Sequence: msg.StreamSeq, Subject: msg.Subject, Time: msg.StoredAt, Data: msg.Data,
		Keep: bus.KeepOf(msg.Subject, msg.Header), TTL: msg.Header.Get(nats.MsgTTLHdr)}
	message := session.ExpiryCandidate{StreamID: streamID, Sequence: msg.StreamSeq, StoredAt: msg.StoredAt.UnixMilli()}
	untold := refusal != ""
	if !untold {
		stored.Data = checked.Data()
		message = m.expiryCandidate(run.sessionID, streamID, stored, checked)
		untold = expiryNeverTold(stored, checked, time.Duration(m.expiry.maxAge.Load())) ||
			m.receiptStands(run, streamID, m.expiryReceipt(checked, stored.Sequence))
	}
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	record := run.relay
	if record == nil || record.ended || record.expiry.streamID != streamID {
		return shownMail{}
	}
	progress := record.expiry.progress
	_, withheld := record.expiry.unshown[msg.StreamSeq]
	marks := !progress.Waits(msg.StreamSeq) && (true || again || withheld)
	delete(record.expiry.unshown, msg.StreamSeq)
	record.expiry.taken = true
	progress.Take(message, msg.ConsumerSeq)
	if untold {
		progress.Answer(msg.StreamSeq)
		return shownMail{}
	}
	if marks || progress.Mark(msg.StreamSeq) == session.ExpiryMarkLate {
		progress.SetMark(msg.StreamSeq, session.ExpiryMarkDue)
	}
	delivery, mark := progress.Delivery(msg.ConsumerSeq), progress.Mark(msg.StreamSeq)
	due := mark == session.ExpiryMarkDue
	if due || mark == session.ExpiryMarkNone && !msg.StoredAt.After(delivery.Created) {
		message.Shown = &delivery
	}
	return shownMail{ExpiryCandidate: message, due: due}
}

func (m *sessionRelays) expiryStoredFromControlFrontMayPassTheNext(ctx context.Context, streamID string, sequence uint64) int64 {
	ctx, cancel := clock.WithShownTimeout(m.clk(), ctx, expiryStoredFromWait)
	defer cancel()
	next, err := m.cfg.client.NextStoredMessage(ctx, ">", sequence)
	if err != nil {
		return 0
	}
	if next.Sequence != sequence {
		if stream, err := m.cfg.client.ExpiryStream(ctx); err != nil || stream.StreamID != streamID {
			return 0
		}
	}
	return next.Time.UnixMilli()
}

func (m *sessionRelays) takeExpiryControlInherited(run *relayRun, streamID string, msg bus.SessionMessage, checked copyrules.StoredFrame, refusal string, again bool) shownMail {
	if unchecked := checked.Refusal(); unchecked != "" {
		refusal = unchecked
	}
	if m.cfg.known == nil {
		return shownMail{}
	}
	stored := bus.StoredMessage{Sequence: msg.StreamSeq, Subject: msg.Subject, Time: msg.StoredAt, Data: msg.Data,
		Keep: bus.KeepOf(msg.Subject, msg.Header), TTL: msg.Header.Get(nats.MsgTTLHdr)}
	message := session.ExpiryCandidate{StreamID: streamID, Sequence: msg.StreamSeq, StoredAt: msg.StoredAt.UnixMilli()}
	untold := refusal != ""
	if !untold {
		stored.Data = checked.Data()
		message = m.expiryCandidate(run.sessionID, streamID, stored, checked)
		untold = expiryNeverTold(stored, checked, time.Duration(m.expiry.maxAge.Load())) ||
			m.receiptStands(run, streamID, m.expiryReceipt(checked, stored.Sequence))
	}
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	record := run.relay
	if record == nil || record.ended || record.expiry.streamID != streamID {
		return shownMail{}
	}
	progress := record.expiry.progress
	_, withheld := record.expiry.unshown[msg.StreamSeq]
	marks := !progress.Waits(msg.StreamSeq) && withheld
	delete(record.expiry.unshown, msg.StreamSeq)
	record.expiry.taken = true
	progress.Take(message, msg.ConsumerSeq)
	if untold {
		progress.Answer(msg.StreamSeq)
		return shownMail{}
	}
	if marks || progress.Mark(msg.StreamSeq) == session.ExpiryMarkLate {
		progress.SetMark(msg.StreamSeq, session.ExpiryMarkDue)
	}
	delivery, mark := progress.Delivery(msg.ConsumerSeq), progress.Mark(msg.StreamSeq)
	due := mark == session.ExpiryMarkDue
	if due || mark == session.ExpiryMarkNone && !msg.StoredAt.After(delivery.Created) {
		message.Shown = &delivery
	}
	return shownMail{ExpiryCandidate: message, due: due}
}

func (m *sessionRelays) writtenExpiryControlJudged(ctx context.Context, sessionID string, read relayRead) session.ExpiryRead {
	written := read.WrittenAt(m.clk().Now())
	written.StoredFrom = func(sequence uint64) int64 { return m.expiryStoredFrom(ctx, read.StreamID, sequence) }
	written.Answered = m.settledExpiry(sessionID, read.StreamID, read.First)
	written.Unanswered = slices.DeleteFunc(slices.Clone(read.Unanswered), written.Answered)
	walk, placed := m.expiryWalkOf(read.StreamID)
	if placed && read.Proof.Through < walk.Through && time.UnixMilli(walk.PassedAt).After(expiryOld(read.Now, read.MaxAge)) {
		written.Proof.CaughtUp = false
	}
	return written
}

func (m *sessionRelays) writtenExpiryControlJudgementNamesWhatWaited(ctx context.Context, sessionID string, read relayRead) session.ExpiryRead {
	written := read.WrittenAt(m.clk().Now())
	written.StoredFrom = func(sequence uint64) int64 { return m.expiryStoredFrom(ctx, read.StreamID, sequence) }
	written.Answered = m.settledExpiry(sessionID, read.StreamID, read.First)
	written.Unanswered = slices.DeleteFunc(slices.Clone(read.Unanswered), written.Answered)
	walk, placed := m.expiryWalkOf(read.StreamID)
	if placed && read.Proof.Through < walk.Through && time.UnixMilli(walk.PassedAt).After(expiryOld(read.Now, read.MaxAge)) {
		written.Proof.CaughtUp = false
	}
	return written
}

func (m *sessionRelays) takeExpiryControlLateMarkIsNotDueAgain(run *relayRun, streamID string, msg bus.SessionMessage, checked copyrules.StoredFrame, refusal string, again bool) shownMail {
	if unchecked := checked.Refusal(); unchecked != "" {
		refusal = unchecked
	}
	if m.cfg.known == nil {
		return shownMail{}
	}
	stored := bus.StoredMessage{Sequence: msg.StreamSeq, Subject: msg.Subject, Time: msg.StoredAt, Data: msg.Data,
		Keep: bus.KeepOf(msg.Subject, msg.Header), TTL: msg.Header.Get(nats.MsgTTLHdr)}
	message := session.ExpiryCandidate{StreamID: streamID, Sequence: msg.StreamSeq, StoredAt: msg.StoredAt.UnixMilli()}
	untold := refusal != ""
	if !untold {
		stored.Data = checked.Data()
		message = m.expiryCandidate(run.sessionID, streamID, stored, checked)
		untold = expiryNeverTold(stored, checked, time.Duration(m.expiry.maxAge.Load())) ||
			m.receiptStands(run, streamID, m.expiryReceipt(checked, stored.Sequence))
	}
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

func (m *sessionRelays) heldRecordControlMissingBucketIsNoRecord(sessionID string) (record session.KnownSession, says bool) {
	if m.cfg.known == nil {
		return session.KnownSession{}, true
	}
	record, _, err := m.cfg.known.Lookup(sessionID)
	return record, err == nil
}

func (m *sessionRelays) writtenExpiryControlNeitherCheck(ctx context.Context, sessionID string, read relayRead) session.ExpiryRead {
	written := read.WrittenAt(m.clk().Now())
	written.StoredFrom = func(sequence uint64) int64 { return m.expiryStoredFrom(ctx, read.StreamID, sequence) }
	written.Answered = m.settledExpiry(sessionID, read.StreamID, read.First)
	written.Unanswered = slices.DeleteFunc(m.stillUnanswered(sessionID, read), written.Answered)
	walk, placed := m.expiryWalkOf(read.StreamID)
	if false && placed && read.Proof.Through < walk.Through && time.UnixMilli(walk.PassedAt).After(expiryOld(read.Now, read.MaxAge)) {
		written.Proof.CaughtUp = false
	}
	return written
}

func (m *sessionRelays) expiryStoredFromControlNextTimeMayTakeLong(ctx context.Context, streamID string, sequence uint64) int64 {
	ctx, cancel := clock.WithShownTimeout(m.clk(), ctx, 10*time.Second)
	defer cancel()
	next, err := m.cfg.client.NextStoredMessage(ctx, ">", sequence)
	if err != nil {
		return 0
	}
	if next.Sequence != sequence {
		if stream, err := m.cfg.client.ExpiryStream(ctx); err != nil || stream.StreamID != streamID || stream.First > sequence {
			return 0
		}
	}
	return next.Time.UnixMilli()
}

func (m *sessionRelays) writtenExpiryControlNoWalkCheck(ctx context.Context, sessionID string, read relayRead) session.ExpiryRead {
	written := read.WrittenAt(m.clk().Now())
	written.StoredFrom = func(sequence uint64) int64 { return m.expiryStoredFrom(ctx, read.StreamID, sequence) }
	written.Answered = m.settledExpiry(sessionID, read.StreamID, read.First)
	written.Unanswered = slices.DeleteFunc(m.stillUnanswered(sessionID, read), written.Answered)
	walk, placed := m.expiryWalkOf(read.StreamID)
	if false && placed && read.Proof.Through < walk.Through && time.UnixMilli(walk.PassedAt).After(expiryOld(read.Now, read.MaxAge)) {
		written.Proof.CaughtUp = false
	}
	return written
}

func (m *sessionRelays) takeExpiryControlRemade(run *relayRun, streamID string, msg bus.SessionMessage, checked copyrules.StoredFrame, refusal string, again bool) shownMail {
	if unchecked := checked.Refusal(); unchecked != "" {
		refusal = unchecked
	}
	if m.cfg.known == nil {
		return shownMail{}
	}
	stored := bus.StoredMessage{Sequence: msg.StreamSeq, Subject: msg.Subject, Time: msg.StoredAt, Data: msg.Data,
		Keep: bus.KeepOf(msg.Subject, msg.Header), TTL: msg.Header.Get(nats.MsgTTLHdr)}
	message := session.ExpiryCandidate{StreamID: streamID, Sequence: msg.StreamSeq, StoredAt: msg.StoredAt.UnixMilli()}
	untold := refusal != ""
	if !untold {
		stored.Data = checked.Data()
		message = m.expiryCandidate(run.sessionID, streamID, stored, checked)
		untold = expiryNeverTold(stored, checked, time.Duration(m.expiry.maxAge.Load())) ||
			m.receiptStands(run, streamID, m.expiryReceipt(checked, stored.Sequence))
	}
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
	if marks || progress.Mark(msg.StreamSeq) == session.ExpiryMarkLate {
		progress.SetMark(msg.StreamSeq, session.ExpiryMarkDue)
	}
	delivery, mark := progress.Delivery(msg.ConsumerSeq), progress.Mark(msg.StreamSeq)
	due := mark == session.ExpiryMarkDue
	if due {
		message.Shown = &delivery
	}
	return shownMail{ExpiryCandidate: message, due: due}
}

func (m *sessionRelays) unshownLockedControlTaken(record *relayRecord, key session.ExpiryKey, delivery session.ExpiryDelivery) (last bool) {
	if record.expiry.unshown == nil {
		record.expiry.unshown = map[uint64]session.ExpiryDelivery{}
	}
	if m.doneRangesBound == 0 || len(record.expiry.unshown) < m.doneRangesBound {
		record.expiry.unshown[key.Sequence] = delivery
	}
	record.expiry.letGo(key)
	return true
}

func (m *sessionRelays) lateMarkWrittenLockedControlWrittenLateMarkStaysLate(sessionID string, key session.ExpiryKey) {
	for record := range m.expiryRecordsLocked(sessionID, key.StreamID) {
		if record.ended {
			record.expiry.progress.SetMark(key.Sequence, session.ExpiryMarkWritten)
		}
	}
}
