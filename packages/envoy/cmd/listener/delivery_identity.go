package main

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nuid"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
)

const relayForgottenTokensKept = 4

const relayDoneRangesBound = 256

const relayFloorReadInterval = contracts.SessionHeartbeat

type relayRecord struct {
	id            string
	sessionID     string
	owner         *relayRun
	ending, ended bool
	endCause      relayCancelReason
	cause         relayStartCause
	started       bool
	positions     map[string]relayPositions
	gain          *bindEvidence
	move          relayMoveJudgment
	identities    map[relayIdentityKey]*relayIdentity
	done          map[string]*seqRanges
	generation    time.Time
	pending       relayConsumerFloor
	floorReadAt   time.Time
	endFloorRead  context.CancelFunc
	open          int
	receiver      string
}

type relayPositions struct {
	boundary, priorDelivered uint64
}

type relayTokenState uint8

const (
	relayTokenPublished relayTokenState = 1 << iota
	relayTokenUnsent
	relayTokenProven
	relayTokenAnswered
	relayTokenSettled
)

type relayToken struct {
	name      string
	sessionID string
	relay     *relayRecord
	identity  *relayIdentity
	notice    bool
	again     bool
	state     relayTokenState
	entry     uint32
}

func (t *relayToken) is(state relayTokenState) bool { return t.state&state != 0 }

type relayConsumerFloor struct {
	streamID            string
	created             time.Time
	ackFloor, delivered uint64
}

type relayIdentityKey struct {
	streamID string
	seq      uint64
}

type relayPhase uint8

const (
	relayPhaseUnsent relayPhase = iota
	relayPhaseSent
	relayPhaseSettled
	relayPhaseAcknowledged
	relayPhaseCompleted
	relayPhaseFinished
)

func (p relayPhase) settled() bool { return p >= relayPhaseSettled }

func (p relayPhase) acknowledged() bool {
	return p == relayPhaseAcknowledged || p == relayPhaseFinished
}

func (p relayPhase) completed() bool { return p >= relayPhaseCompleted }

type relayReceiptMark uint8

const (
	relayReceiptNone relayReceiptMark = iota
	relayReceiptOpen
	relayReceiptClosed
)

type relayRoleState uint8

const (
	relayRoleNone relayRoleState = iota
	relayRoleOwed
	relayRoleInFlight
	relayRoleSent
)

type relayIdentity struct {
	key            relayIdentityKey
	storedAt       time.Time
	phase          relayPhase
	sends          int
	receipt        relayReceiptMark
	role           relayRoleState
	roleReceipt    *relayRoleReceipt
	nakPending     bool
	refused        bool
	notices        []string
	noticeEvicted  bool
	entry, entries uint32
	forgotten      []*relayToken
}

type seqRanges []seqRange

type seqRange struct{ first, last uint64 }

func (r seqRanges) at(seq uint64) int {
	i, _ := slices.BinarySearchFunc(r, seq, func(span seqRange, seq uint64) int {
		switch {
		case span.last < seq:
			return -1
		case span.first > seq:
			return 1
		}
		return 0
	})
	return i
}

func (r seqRanges) contains(seq uint64) bool {
	i := r.at(seq)
	return i < len(r) && r[i].first <= seq
}

func (r *seqRanges) add(seq uint64) {
	ranges := *r
	i := ranges.at(seq)
	if i < len(ranges) && ranges[i].first <= seq {
		return
	}
	joinsBefore := i > 0 && ranges[i-1].last+1 == seq
	joinsAfter := i < len(ranges) && ranges[i].first == seq+1
	switch {
	case joinsBefore && joinsAfter:
		ranges[i-1].last = ranges[i].last
		ranges = slices.Delete(ranges, i, i+1)
	case joinsBefore:
		ranges[i-1].last = seq
	case joinsAfter:
		ranges[i].first = seq
	default:
		ranges = slices.Insert(ranges, i, seqRange{first: seq, last: seq})
	}
	*r = ranges
}

func (r *seqRanges) dropThrough(floor uint64) {
	ranges := *r
	i := ranges.at(floor)
	if i < len(ranges) && ranges[i].first <= floor {
		ranges[i].first = floor + 1
		if ranges[i].first > ranges[i].last {
			i++
		}
	}
	*r = slices.Delete(ranges, 0, i)
}

func relayEndedBy(cause relayCancelReason) bool {
	switch cause {
	case relayCancelNotOurs, relayCancelSessionGone, relayCancelListenerStopping, relayCancelBindingLost:
		return true
	}
	return false
}

func (m *sessionRelays) relayFor(sessionID string, previous, run *relayRun, cause relayStartCause) (*relayRecord, bool) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	var record *relayRecord
	if previous != nil && previous.relay != nil && !previous.relay.ended && !previous.relay.ending &&
		!relayEndedBy(relayCancelReason(previous.endedFor.Load())) {
		record = previous.relay
	} else {
		record = &relayRecord{id: nuid.Next(), sessionID: sessionID, gain: run.gain, cause: cause}
		if m.records == nil {
			m.records = map[*relayRecord]struct{}{}
		}
		m.records[record] = struct{}{}
	}
	joined := record.owner != nil && record.started
	record.owner, run.relay = run, record
	return record, joined
}

func (m *sessionRelays) relayStarted(run *relayRun, start bus.SessionConsumerStart) {
	m.framesMu.Lock()
	record := run.relay
	if record == nil || record.ended {
		m.framesMu.Unlock()
		return
	}
	first := !record.started
	if record.positions == nil {
		record.positions = map[string]relayPositions{}
	}
	position, seen := record.positions[start.StreamID]
	if !seen || start.Created {
		position.boundary = max(position.boundary, start.LastSeq)
	}
	position.priorDelivered = max(position.priorDelivered, start.PriorDelivered)
	record.positions[start.StreamID] = position
	if first {
		record.started = true
		record.move = judgeMove(m.moves.take(record.sessionID, m.bindEpoch()), record.gain, start)
		if record.move.kind != "" {
			m.outcomes().moved(record.move.kind)
		}
	}
	record.generation, record.pending = start.CreatedAt, relayConsumerFloor{}
	for streamID, done := range record.done {
		if start.StreamID != "" && streamID != start.StreamID {
			delete(record.done, streamID)
			continue
		}
		done.dropThrough(start.AckFloor)
	}
	for key, identity := range record.identities {
		if start.StreamID != "" && key.streamID != start.StreamID || key.seq <= start.AckFloor {
			m.floorReadLocked(record, identity)
		}
	}
	captured := relayStartRecord{sessionID: record.sessionID, relayID: record.id, runID: run.id, cause: record.cause, lastSeq: start.LastSeq, move: record.move}
	boundary := position.boundary
	m.framesMu.Unlock()
	if first {
		if record.gain != nil {
			m.startRecordHold(captured)
		}
		m.log.relayStart(captured)
	}
	if start.Created {
		m.log.consumerRecreated(captured.sessionID, captured.relayID, captured.runID, start.LastSeq, boundary)
	}
}

func (m *sessionRelays) startRecordHold(r relayStartRecord) {
	point := observationPoint{SessionID: r.sessionID, RelayID: r.relayID, RunID: r.runID, BindID: r.move.bind.bindID, Acquisition: r.move.bind.acquisition}
	observeRelayStartBeforeRecord(m.ctx, point)
	if m.beforeStartRecord != nil {
		m.beforeStartRecord(point)
	}
}

func (m *sessionRelays) floorOffered(run *relayRun, floor relayConsumerFloor) {
	if floor.created.IsZero() {
		return
	}
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	record := run.relay
	if record == nil || record.ended || !floor.created.Equal(record.generation) {
		return
	}
	if !record.pending.created.IsZero() && record.pending.streamID == floor.streamID {
		return
	}
	record.pending = floor
}

func (m *sessionRelays) floorPassedLocked(record *relayRecord, key relayIdentityKey) {
	floor := record.pending
	if floor.created.IsZero() || key.streamID != floor.streamID || key.seq <= max(floor.delivered, floor.ackFloor) {
		return
	}
	if done := record.done[key.streamID]; done != nil {
		done.dropThrough(floor.ackFloor)
	}
	for settled, identity := range record.identities {
		if settled.streamID == key.streamID && settled.seq <= floor.ackFloor {
			m.floorReadLocked(record, identity)
		}
	}
	record.pending = relayConsumerFloor{}
}

func floorDrops(identity *relayIdentity) bool {
	return identity.phase.completed() || identity.phase.settled() && identity.entry == 0
}

func (m *sessionRelays) floorReadLocked(record *relayRecord, identity *relayIdentity) {
	if !floorDrops(identity) {
		return
	}
	m.receiptAfterAckLocked(record, identity)
	m.dropIdentityLocked(record, identity)
}

func (m *sessionRelays) identityLocked(record *relayRecord, key relayIdentityKey) *relayIdentity {
	m.floorPassedLocked(record, key)
	if identity, ok := record.identities[key]; ok {
		return identity
	}
	if done := record.done[key.streamID]; done != nil && done.contains(key.seq) {
		return nil
	}
	if record.identities == nil {
		record.identities = map[relayIdentityKey]*relayIdentity{}
	}
	identity := &relayIdentity{key: key}
	record.identities[key] = identity
	return identity
}

func (m *sessionRelays) dropIdentityLocked(record *relayRecord, identity *relayIdentity) {
	m.dropForgottenLocked(identity)
	delete(record.identities, identity.key)
}

func (m *sessionRelays) dropForgottenLocked(identity *relayIdentity) {
	for _, kept := range identity.forgotten {
		delete(m.forgotten, kept.name)
	}
	identity.forgotten = nil
}

func (m *sessionRelays) frameRecordedLocked(frame *relayFrame, msg bus.SessionMessage) {
	record := frame.relay
	if record == nil || record.ended {
		return
	}
	identity := m.identityLocked(record, relayIdentityKey{streamID: frame.streamID, seq: frame.streamSeq})
	if identity == nil {
		frame.whole.again, frame.folded = true, true
		return
	}
	if identity.storedAt.IsZero() {
		identity.storedAt = msg.StoredAt
	}
	if frame.receipt != nil && identity.roleReceipt == nil {
		identity.roleReceipt = frame.receipt
	}
	switch {
	case identity.nakPending:
		identity.nakPending, frame.afterNak = false, true
	case identity.sends > 0 || msg.Delivered > 1 || frame.streamSeq <= record.positions[frame.streamID].priorDelivered:
		frame.whole.again = true
	}
	frame.identity = identity
}

func (m *sessionRelays) framePublished(frame *relayFrame, whole bool) {
	if frame.relay == nil {
		return
	}
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	published := frame.whole
	if !whole {
		published = frame.notice
	}
	proven := published.is(relayTokenProven)
	published.state &^= relayTokenProven
	m.publishedLocked(published)
	if !proven {
		m.sentLocked(frame.relay, frame.identity, published.again)
	}
}

func (m *sessionRelays) sentLocked(record *relayRecord, identity *relayIdentity, again bool) {
	if record == nil || record.ended {
		return
	}
	if identity != nil {
		identity.sends++
		if identity.phase == relayPhaseUnsent {
			identity.phase = relayPhaseSent
		}
	}
	m.outcomes().sent(again)
}

func (m *sessionRelays) publishedLocked(token *relayToken) {
	if token.is(relayTokenPublished) {
		return
	}
	token.state = token.state&^relayTokenUnsent | relayTokenPublished
	if identity := token.identity; identity != nil && m.forgotten[token.name] == token {
		identity.forgotten = append(slices.DeleteFunc(identity.forgotten, func(kept *relayToken) bool { return kept == token }), token)
		m.boundForgottenLocked(identity)
	}
}

func (m *sessionRelays) unsentLocked(token *relayToken) {
	token.state &^= relayTokenProven
	if token.is(relayTokenPublished) {
		return
	}
	token.state |= relayTokenUnsent
	if identity := token.identity; identity != nil && m.forgotten[token.name] == token {
		delete(m.forgotten, token.name)
		identity.forgotten = slices.DeleteFunc(identity.forgotten, func(kept *relayToken) bool { return kept == token })
	}
}

func unseenToken(token *relayToken) bool {
	return token.state&(relayTokenPublished|relayTokenAnswered) == relayTokenPublished
}

func (m *sessionRelays) unseenLocked() map[*relayIdentity]bool {
	unseen := map[*relayIdentity]bool{}
	for _, frame := range m.frames {
		if frame.identity != nil && unseenToken(frame.whole) {
			unseen[frame.identity] = true
		}
	}
	for _, kept := range m.forgotten {
		if kept.identity != nil && !kept.notice && unseenToken(kept) {
			unseen[kept.identity] = true
		}
	}
	return unseen
}

func owedNow(identity *relayIdentity, unseen map[*relayIdentity]bool) bool {
	return !identity.phase.completed() && (identity.entry != 0 || identity.sends > 0 && (!identity.phase.settled() || unseen[identity]))
}

type relayRemoval uint8

const (
	relayRemovalNotFound relayRemoval = iota
	relayRemovalBelowFirst
	relayRemovalOtherStream
)

// removedLocked applies the stream's removal of a message (how) and reports whether it counts a
// stream_removed expiry, which only an owed message the relay has not acknowledged does. A message
// the relay acknowledged left the stream by that acknowledgement, so while it is owed it stays in
// the record, and in the owed readings, until the record drops it.
func (m *sessionRelays) removedLocked(record *relayRecord, identity *relayIdentity, how relayRemoval, owed bool) bool {
	switch {
	case how == relayRemovalOtherStream:
	case identity.phase == relayPhaseUnsent:
		m.settleLocked(record, identity)
	case owed && !identity.phase.acknowledged():
		m.settleLocked(record, identity)
		m.dropIdentityLocked(record, identity)
		return true
	case how == relayRemovalNotFound, owed:
		return false
	}
	m.receiptAfterAckLocked(record, identity)
	m.dropIdentityLocked(record, identity)
	return false
}

func (m *sessionRelays) framePublishFailed(frame *relayFrame) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	proven := frame.whole.is(relayTokenPublished) || frame.notice != nil && frame.notice.is(relayTokenPublished)
	m.unsentLocked(frame.whole)
	if identity := frame.identity; frame.afterNak && !proven && identity != nil && !identity.phase.acknowledged() {
		identity.nakPending = true
	}
}

func (m *sessionRelays) dropTokensLocked(token string, frame *relayFrame) {
	delete(m.frames, token)
	delete(m.noticeFrames, frame.noticeToken())
}

func (m *sessionRelays) receiptLocked(record *relayRecord, identity *relayIdentity) {
	if identity.receipt != relayReceiptNone || identity.phase.completed() {
		return
	}
	m.outcomes().received(identity.key.seq <= record.positions[identity.key.streamID].boundary)
	if identity.phase == relayPhaseAcknowledged {
		identity.receipt = relayReceiptClosed
		return
	}
	identity.receipt = relayReceiptOpen
	record.open++
	m.openReceipts++
}

func (m *sessionRelays) closeReceiptLocked(record *relayRecord, identity *relayIdentity) {
	if identity.receipt == relayReceiptOpen {
		identity.receipt = relayReceiptClosed
		record.open--
		m.openReceipts--
	}
}

func (m *sessionRelays) settleLocked(record *relayRecord, identity *relayIdentity) {
	if record.done == nil {
		record.done = map[string]*seqRanges{}
	}
	done := record.done[identity.key.streamID]
	if done == nil {
		done = &seqRanges{}
		record.done[identity.key.streamID] = done
	}
	done.add(identity.key.seq)
	m.floorReadDueLocked(record, identity.key.streamID, len(*done)+keptOn(record, identity.key.streamID))
}

func keptOn(record *relayRecord, streamID string) int {
	kept := 0
	for key, identity := range record.identities {
		if identity.phase.settled() && key.streamID == streamID {
			kept++
		}
	}
	return kept
}

func (m *sessionRelays) floorReadDueLocked(record *relayRecord, streamID string, held int) {
	if m.doneRangesBound == 0 || held <= m.doneRangesBound || record.endFloorRead != nil ||
		!record.pending.created.IsZero() && record.pending.streamID == streamID {
		return
	}
	now := m.clk().Now()
	if !record.floorReadAt.IsZero() && now.Sub(record.floorReadAt) < m.floorReadInterval {
		return
	}
	ctx, end := context.WithCancel(m.ctx)
	record.floorReadAt, record.endFloorRead = now, end
	run, generation := record.owner, record.generation
	m.runs.Go(func() {
		m.readFloor(ctx, run, streamID, generation)
		m.framesMu.Lock()
		record.endFloorRead = nil
		m.framesMu.Unlock()
		end()
	})
}

func (m *sessionRelays) readFloor(ctx context.Context, run *relayRun, streamID string, generation time.Time) {
	callCtx, cancel := clock.WithShownTimeout(m.clk(), ctx, relayRestartCallBudget())
	info, err := m.delivery.consumers.Info(callCtx, run.sessionID)
	cancel()
	switch {
	case err == nil && info.Created.Equal(generation):
		m.floorOffered(run, relayConsumerFloor{streamID: streamID, created: info.Created, delivered: info.Delivered.Stream,
			ackFloor: bus.AckFloor(bus.ConsumerPosition{
				AckFloorStream: info.AckFloor.Stream, AckFloorConsumer: info.AckFloor.Consumer,
				OptStartSeq: info.Config.OptStartSeq, DeliveredStream: info.Delivered.Stream,
				NumAckPending: info.NumAckPending,
			})})
	case err == nil, ctx.Err() != nil, errors.Is(err, bus.ErrSessionConsumerNotFound), errors.Is(err, bus.ErrNoSessionConsumerName):
	default:
		m.logger.Warn("session relay could not read its consumer for a floor to prune its record to",
			slog.String("session_id", run.sessionID), slog.String("error", err.Error()))
	}
}

func (m *sessionRelays) heldLocked(record *relayRecord, identity *relayIdentity) bool {
	return record != nil && identity != nil && record.identities[identity.key] == identity
}

func (m *sessionRelays) countingLocked(record *relayRecord, identity *relayIdentity) bool {
	return identity != nil && !identity.phase.completed() && m.heldLocked(record, identity)
}

func (m *sessionRelays) proveLocked(token *relayToken, record *relayRecord, identity *relayIdentity) {
	if !token.is(relayTokenPublished) {
		if !token.is(relayTokenUnsent) {
			token.state |= relayTokenProven
		}
		m.sentLocked(record, identity, token.again)
	}
	m.publishedLocked(token)
}

// replyCountedLocked routes an answer through token, live or through a forgotten token, to its
// event's transition: a progress (E4), an edge relay socket's answer to a copy it withholds (edge;
// refused for one that counts a refusal under reason), or the session's received (E3), done (E5)
// or nak (E6).
func (m *sessionRelays) replyCountedLocked(token *relayToken, record *relayRecord, identity *relayIdentity, reply string, live, edge, refused bool, reason string) {
	if record == nil || record.ended {
		return
	}
	switch {
	case reply == bus.RelayReplyProgress:
		m.progressLocked(token, record, identity)
	case edge:
		m.edgeAnsweredLocked(token, record, identity, reply, live, refused, reason)
	case reply == bus.RelayReplyReceived:
		m.receivedLocked(token, record, identity)
	case reply == bus.RelayReplyDone && token.notice:
		m.noticeDoneLocked(token, record, identity)
	case reply == bus.RelayReplyDone:
		m.wholeDoneLocked(token, record, identity)
	case reply == bus.RelayReplyNak:
		m.sessionNakLocked(token, record, identity, live)
	}
}

// progressLocked is a progress (E4): it proves its copy and moves nothing else.
func (m *sessionRelays) progressLocked(token *relayToken, record *relayRecord, identity *relayIdentity) {
	m.proveLocked(token, record, identity)
}

// receivedLocked is the session's received (E3): First, and for a whole copy the receipt.
func (m *sessionRelays) receivedLocked(token *relayToken, record *relayRecord, identity *relayIdentity) {
	m.proveLocked(token, record, identity)
	m.firstAnswerLocked(record, identity, token)
	if !token.notice && m.countingLocked(record, identity) {
		m.receiptLocked(record, identity)
	}
}

// wholeDoneLocked is the session's done to a whole copy (E5w): the completion, when the done is
// its entry's settling answer and the message is not completed.
func (m *sessionRelays) wholeDoneLocked(token *relayToken, record *relayRecord, identity *relayIdentity) {
	m.proveLocked(token, record, identity)
	if m.settlingAnswerLocked(token, record, identity) && m.countingLocked(record, identity) {
		m.completedLocked(record, identity)
	}
}

// noticeDoneLocked is the session's done to a notice (E5n): it clears the notice's pending mark,
// and settles the message with its too_large refusal when the done is its entry's settling answer
// and the message is not completed.
func (m *sessionRelays) noticeDoneLocked(token *relayToken, record *relayRecord, identity *relayIdentity) {
	m.proveLocked(token, record, identity)
	noticeAnsweredLocked(token, identity)
	if m.settlingAnswerLocked(token, record, identity) && m.countingLocked(record, identity) {
		m.noticeSettledLocked(record, identity)
	}
}

// settlingAnswerLocked gives a done's token its first answer if it has none and reports whether
// the done is its open entry's settling answer, which closes the entry.
func (m *sessionRelays) settlingAnswerLocked(token *relayToken, record *relayRecord, identity *relayIdentity) bool {
	if !token.is(relayTokenAnswered) {
		m.firstAnswerLocked(record, identity, token)
	}
	if identity == nil || identity.entry == 0 || token.entry != identity.entry {
		return false
	}
	identity.entry = 0
	return true
}

// sessionNakLocked is the session's nak (E6): it counts the nak and closes the entry when its
// token is of the open entry.
func (m *sessionRelays) sessionNakLocked(token *relayToken, record *relayRecord, identity *relayIdentity, live bool) {
	m.proveLocked(token, record, identity)
	noticeAnsweredLocked(token, identity)
	m.nakLocked(identity, token, live)
	if identity != nil && identity.entry != 0 && token.entry == identity.entry {
		identity.entry = 0
	}
}

// edgeAnsweredLocked is an edge relay socket's answer to a copy it withholds (E7), which is no
// first answer and moves no entry: a withheld done or nak to a whole copy, or a withheld received,
// counts the refusal and the done settles the message; a done to a notice settles it under its
// too_large refusal; a nak to a notice, or with the bare mark, is a session's nak.
func (m *sessionRelays) edgeAnsweredLocked(token *relayToken, record *relayRecord, identity *relayIdentity, reply string, live, refused bool, reason string) {
	m.proveLocked(token, record, identity)
	if reply == bus.RelayReplyNak || reply == bus.RelayReplyDone {
		noticeAnsweredLocked(token, identity)
	}
	switch {
	case refused && !token.notice:
		switch {
		case !m.countingLocked(record, identity):
		case reply == bus.RelayReplyDone:
			m.edgeSettledLocked(record, identity, reason)
		default:
			m.refusedLocked(identity, reason)
		}
	case reply == bus.RelayReplyNak:
		m.nakLocked(identity, token, live)
	case reply == bus.RelayReplyDone && m.countingLocked(record, identity):
		m.noticeSettledLocked(record, identity)
	}
}

func noticeAnsweredLocked(token *relayToken, identity *relayIdentity) {
	if token.notice && identity != nil {
		identity.notices = slices.DeleteFunc(identity.notices, func(pending string) bool { return pending == token.name })
	}
}

func (m *sessionRelays) firstAnswerLocked(record *relayRecord, identity *relayIdentity, token *relayToken) {
	token.state |= relayTokenAnswered
	if identity == nil {
		return
	}
	if identity.entry == 0 {
		identity.entries++
		identity.entry = identity.entries
		if identity.phase == relayPhaseSettled && m.heldLocked(record, identity) {
			identity.phase = relayPhaseSent
		}
	}
	token.entry = identity.entry
}

func (m *sessionRelays) nakLocked(identity *relayIdentity, token *relayToken, live bool) {
	if !live {
		if token.is(relayTokenSettled) {
			return
		}
		token.state |= relayTokenSettled
	}
	m.outcomes().count(outcomeNak)
	if identity != nil && !identity.phase.acknowledged() {
		identity.nakPending = true
	}
}

func (m *sessionRelays) settledWithoutCompletionLocked(record *relayRecord, identity *relayIdentity) {
	m.closeReceiptLocked(record, identity)
	if !identity.phase.settled() {
		identity.phase = relayPhaseSettled
	}
	m.settleLocked(record, identity)
}

func (m *sessionRelays) noticeSettledLocked(record *relayRecord, identity *relayIdentity) {
	identity.notices = nil
	m.refusedLocked(identity, refusalTooLarge)
	m.settledWithoutCompletionLocked(record, identity)
}

func (m *sessionRelays) edgeSettledLocked(record *relayRecord, identity *relayIdentity, reason string) {
	m.refusedLocked(identity, reason)
	m.settledWithoutCompletionLocked(record, identity)
}

func (m *sessionRelays) completedLocked(record *relayRecord, identity *relayIdentity) {
	m.receiptLocked(record, identity)
	m.outcomes().count(outcomeDone)
	acknowledged := identity.phase.acknowledged()
	identity.phase = relayPhaseCompleted
	if acknowledged {
		identity.phase = relayPhaseFinished
	}
	m.closeReceiptLocked(record, identity)
	m.settleLocked(record, identity)
	if identity.roleReceipt != nil {
		identity.role = relayRoleOwed
	}
	if acknowledged {
		m.receiptAfterAckLocked(record, identity)
	}
	m.dropFinishedLocked(record, identity)
}

func finishedIdentity(identity *relayIdentity) bool {
	return identity.phase == relayPhaseFinished && (identity.role == relayRoleNone || identity.role == relayRoleSent)
}

func (m *sessionRelays) dropFinishedLocked(record *relayRecord, identity *relayIdentity) {
	if finishedIdentity(identity) && m.heldLocked(record, identity) {
		m.dropIdentityLocked(record, identity)
	}
}

// acknowledgedLocked is the one transition of an acknowledgement the relay sent for a message
// the record holds, in a frame's answer, outside it, or for a copy the relay withholds itself.
func (m *sessionRelays) acknowledgedLocked(record *relayRecord, identity *relayIdentity) {
	if record == nil || record.ended || !m.heldLocked(record, identity) {
		return
	}
	m.closeReceiptLocked(record, identity)
	switch identity.phase {
	case relayPhaseUnsent, relayPhaseSent, relayPhaseSettled:
		identity.phase = relayPhaseAcknowledged
	case relayPhaseCompleted:
		identity.phase = relayPhaseFinished
	}
	m.settleLocked(record, identity)
	identity.nakPending = false
	m.receiptAfterAckLocked(record, identity)
	m.dropFinishedLocked(record, identity)
}

func (m *sessionRelays) acknowledgedOf(run *relayRun, streamID string, seq uint64) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	if record := run.relay; record != nil {
		m.acknowledgedLocked(record, record.identities[relayIdentityKey{streamID: streamID, seq: seq}])
	}
}

// receiverSeenLocked closes the open client entries of a session whose delivery receiver changed:
// a new client instance holds none of the old one's entries, so their answers never come, and an
// answer through one of their tokens is a new client entry's first answer.
func (m *sessionRelays) receiverSeenLocked(record *relayRecord, receiver string) {
	if record == nil || record.ended || receiver == "" {
		return
	}
	if record.receiver != "" && record.receiver != receiver {
		for _, identity := range record.identities {
			if identity.entry != 0 {
				m.entryClosedLocked(record, identity)
			}
		}
	}
	record.receiver = receiver
}

func (m *sessionRelays) entryClosedLocked(record *relayRecord, identity *relayIdentity) {
	closed := identity.entry
	identity.entry = 0
	reopen := func(token *relayToken) {
		if token != nil && token.entry == closed {
			token.state &^= relayTokenAnswered
			token.entry = 0
		}
	}
	for _, kept := range identity.forgotten {
		reopen(kept)
	}
	for _, frame := range m.frames {
		if frame.relay == record && frame.identity == identity {
			reopen(frame.whole)
			reopen(frame.notice)
		}
	}
}

func (m *sessionRelays) receiptClaimLocked(record *relayRecord, identity *relayIdentity) *relayRoleReceipt {
	if record == nil || record.ended || !m.heldLocked(record, identity) || !identity.phase.completed() || identity.role != relayRoleOwed {
		return nil
	}
	identity.role = relayRoleInFlight
	return identity.roleReceipt
}

func (m *sessionRelays) receiptAfterAckLocked(record *relayRecord, identity *relayIdentity) {
	owed := m.receiptClaimLocked(record, identity)
	if owed == nil {
		return
	}
	m.lines.Add()
	go func() {
		defer m.lines.Done()
		m.settleOwedReceipt(context.Background(), record.sessionID, record, identity, owed, nil)
	}()
}

// receiptInFrameLocked claims the role receipt that a live frame's answer publishes before its
// acknowledgement. A frame whose message the record does not hold owes one unless it answered a
// notice or a withheld copy or its message folded into the done ranges.
func (m *sessionRelays) receiptInFrameLocked(frame *relayFrame, notice, withheld bool) *relayRoleReceipt {
	if frame.identity == nil {
		if frame.receipt != nil && !notice && !withheld && !frame.folded {
			return frame.receipt
		}
		return nil
	}
	return m.receiptClaimLocked(frame.relay, frame.identity)
}

type relayReceiptResult uint8

const (
	relayReceiptStored relayReceiptResult = iota
	relayReceiptRefused
	relayReceiptUnstored
)

func (r relayReceiptResult) label() string {
	switch r {
	case relayReceiptStored:
		return "stored"
	case relayReceiptRefused:
		return "refused"
	}
	return "not_stored"
}

// receiptResultLocked applies a role receipt's publish result to its message as the message
// stands at the result, and returns the result to count (none for a failure the frame's next
// copy retries) and the answer frame, the claiming frame or nil, gives the consumer.
func (m *sessionRelays) receiptResultLocked(record *relayRecord, identity *relayIdentity, frame *relayFrame, result relayReceiptResult) (string, string) {
	retry := result == relayReceiptUnstored && frame != nil && frame.delivered < relayReceiptDeliveries
	switch {
	case record == nil || record.ended || !m.heldLocked(record, identity):
		switch {
		case frame == nil:
			return result.label(), ""
		case retry:
			return "", bus.RelayReplyNak
		}
		return result.label(), bus.RelayReplyDone
	case identity.phase == relayPhaseCompleted && frame != nil:
		if retry {
			identity.role = relayRoleOwed
			return "", bus.RelayReplyNak
		}
		identity.role = relayRoleSent
		return result.label(), bus.RelayReplyDone
	}
	identity.role = relayRoleSent
	m.dropFinishedLocked(record, identity)
	return result.label(), ""
}

func (m *sessionRelays) refusedLocked(identity *relayIdentity, reason string) {
	if identity.refused {
		return
	}
	identity.refused = true
	m.outcomes().refused(reason)
}

func (m *sessionRelays) refuse(run *relayRun, streamID string, msg bus.SessionMessage, reason string, acked bool) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	record, identity := m.messageIdentityLocked(run, streamID, msg)
	if identity == nil {
		return
	}
	if !identity.phase.settled() {
		m.refusedLocked(identity, reason)
	}
	if acked {
		m.acknowledgedLocked(record, identity)
	}
}

func (m *sessionRelays) messageIdentityLocked(run *relayRun, streamID string, msg bus.SessionMessage) (*relayRecord, *relayIdentity) {
	record := run.relay
	if record == nil || record.ended {
		return nil, nil
	}
	identity := m.identityLocked(record, relayIdentityKey{streamID: streamID, seq: msg.StreamSeq})
	if identity != nil && identity.storedAt.IsZero() {
		identity.storedAt = msg.StoredAt
	}
	return record, identity
}

func (m *sessionRelays) forgetFrameLocked(token string, frame *relayFrame) {
	m.dropTokensLocked(token, frame)
	if !m.forgetsLocked(frame) {
		return
	}
	m.keepForgottenLocked(frame, frame.whole)
	m.keepForgottenLocked(frame, frame.notice)
	m.boundForgottenLocked(frame.identity)
}

func (m *sessionRelays) retiredLocked(frame *relayFrame, notice, edge bool) {
	if !m.forgetsLocked(frame) {
		return
	}
	answered, other := frame.whole, frame.notice
	if notice {
		answered, other = other, answered
	}
	if edge {
		m.keepForgottenLocked(frame, answered)
	}
	m.keepForgottenLocked(frame, other)
	m.boundForgottenLocked(frame.identity)
}

func (m *sessionRelays) forgetsLocked(frame *relayFrame) bool {
	identity := frame.identity
	return frame.relay != nil && !frame.relay.ended && m.heldLocked(frame.relay, identity) && !finishedIdentity(identity)
}

func (m *sessionRelays) keepForgottenLocked(frame *relayFrame, token *relayToken) {
	if token == nil || token.is(relayTokenUnsent) {
		return
	}
	if m.forgotten == nil {
		m.forgotten = map[string]*relayToken{}
	}
	token.sessionID, token.relay, token.identity = frame.run.sessionID, frame.relay, frame.identity
	m.forgotten[token.name] = token
	frame.identity.forgotten = append(frame.identity.forgotten, token)
}

func (m *sessionRelays) boundForgottenLocked(identity *relayIdentity) {
	drop := -relayForgottenTokensKept
	for _, kept := range identity.forgotten {
		if kept.is(relayTokenPublished) {
			drop++
		}
	}
	if drop <= 0 {
		return
	}
	identity.forgotten = slices.DeleteFunc(identity.forgotten, func(kept *relayToken) bool {
		if drop == 0 || !kept.is(relayTokenPublished) {
			return false
		}
		drop--
		delete(m.forgotten, kept.name)
		return true
	})
}

func (m *sessionRelays) endRelayOf(run *relayRun, cause relayCancelReason) {
	m.framesMu.Lock()
	record := run.relay
	if record == nil || record.ended {
		m.framesMu.Unlock()
		return
	}
	if record.owner == run && !run.returned {
		record.ending, record.endCause = true, cause
		m.framesMu.Unlock()
		return
	}
	m.finish(record, cause)
}

func (m *sessionRelays) runExited(run *relayRun, cause relayCancelReason) {
	m.framesMu.Lock()
	run.returned = true
	record := run.relay
	if record == nil || record.ended || record.owner != run || !(record.ending || relayEndedBy(cause)) {
		m.framesMu.Unlock()
		return
	}
	if record.ending {
		cause = record.endCause
	}
	m.finish(record, cause)
}

func (m *sessionRelays) finish(record *relayRecord, cause relayCancelReason) {
	started, runID := record.started, record.owner.id
	open := m.finishLocked(record)
	m.framesMu.Unlock()
	m.outcomes().relayEnded(open)
	if started {
		m.log.relayEnd(record.sessionID, record.id, runID, cause, open)
	}
}

func (m *sessionRelays) finishLocked(record *relayRecord) int {
	record.ended = true
	if record.endFloorRead != nil {
		record.endFloorRead()
	}
	open := record.open
	m.openReceipts -= record.open
	for _, identity := range record.identities {
		if !identity.phase.settled() && (len(identity.notices) > 0 || identity.noticeEvicted) {
			m.refusedLocked(identity, refusalTooLarge)
		}
		for _, kept := range identity.forgotten {
			delete(m.forgotten, kept.name)
		}
	}
	delete(m.records, record)
	record.identities, record.done, record.open = nil, nil, 0
	return open
}

func (m *sessionRelays) openReceiptsNow() int {
	if m == nil {
		return 0
	}
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	return m.openReceipts
}

func (m *sessionRelays) awaitingReceiptsNow() int {
	if m == nil {
		return 0
	}
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	unseen := m.unseenLocked()
	awaiting := 0
	for record := range m.records {
		for _, identity := range record.identities {
			if identity.receipt == relayReceiptNone && owedNow(identity, unseen) {
				awaiting++
			}
		}
	}
	return awaiting
}

func (m *sessionRelays) owedOldestSeconds(state string) float64 {
	if m == nil || (state != recipientLive && state != recipientUnresponsive) {
		return 0
	}
	type owed struct {
		sessionID string
		storedAt  time.Time
	}
	var oldest []owed
	m.framesMu.Lock()
	unseen := m.unseenLocked()
	for record := range m.records {
		var first time.Time
		for _, identity := range record.identities {
			if owedNow(identity, unseen) && (first.IsZero() || identity.storedAt.Before(first)) {
				first = identity.storedAt
			}
		}
		if !first.IsZero() {
			oldest = append(oldest, owed{sessionID: record.sessionID, storedAt: first})
		}
	}
	m.framesMu.Unlock()
	now := m.clk().Now()
	var age time.Duration
	for _, o := range oldest {
		if recipientStateOf(m.sessions, o.sessionID) == state {
			age = max(age, now.Sub(o.storedAt))
		}
	}
	return age.Seconds()
}

func recipientStateOf(sessions *session.SessionRegistry, sessionID string) string {
	if sessions != nil {
		if _, state := sessions.Lookup(sessionID); state == session.Live {
			return recipientLive
		}
	}
	return recipientUnresponsive
}

func relayAnswerOf(msg *nats.Msg, reply string) (counted, withheld bool, reason string) {
	if msg.Header == nil {
		return false, false, ""
	}
	marked := msg.Header.Get(relayHeaderWithheld) == "true"
	settles := reply == bus.RelayReplyNak || reply == bus.RelayReplyDone
	switch {
	case msg.Header.Get(relayHeaderAnswer) == relayAnswerWithheld:
		return true, settles, msg.Header.Get(relayHeaderAnswerReason)
	case marked && reply == bus.RelayReplyDone:
		return true, true, metrics.Other
	}
	return false, marked && settles, ""
}
