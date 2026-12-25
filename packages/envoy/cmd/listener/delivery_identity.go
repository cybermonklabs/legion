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
	receipt   *relayRoleReceipt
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

type relayIdentity struct {
	key            relayIdentityKey
	storedAt       time.Time
	sends          int
	received, open bool
	completed      bool
	nakPending     bool
	refused        bool
	notices        []string
	noticeEvicted  bool
	settled        bool
	acked          bool
	wantsReceipt   bool
	receiptSent    bool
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
		if identity.settled && identity.entry == 0 && (start.StreamID != "" && key.streamID != start.StreamID || key.seq <= start.AckFloor) {
			m.dropIdentityLocked(record, identity)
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
		if identity.settled && identity.entry == 0 && settled.streamID == key.streamID && settled.seq <= floor.ackFloor {
			m.dropIdentityLocked(record, identity)
		}
	}
	record.pending = relayConsumerFloor{}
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
	if frame.receipt != nil {
		identity.wantsReceipt = true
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
	return !identity.completed && (identity.entry != 0 || identity.sends > 0 && (!identity.settled || unseen[identity]))
}

// removedLocked drops an owed message the stream removed and reports whether it counts a
// stream_removed expiry. A message the relay acknowledged left the stream by that acknowledgement,
// so it counts none and stays in the record, and in the owed readings, until the record drops it.
func (m *sessionRelays) removedLocked(record *relayRecord, identity *relayIdentity) bool {
	if identity.acked {
		return false
	}
	if identity.settled {
		m.dropIdentityLocked(record, identity)
		return true
	}
	m.settleLocked(record, identity, false)
	return true
}

func (m *sessionRelays) framePublishFailed(frame *relayFrame) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	m.unsentLocked(frame.whole)
	if identity := frame.identity; frame.afterNak && identity != nil && !identity.acked {
		identity.nakPending = true
	}
}

func (m *sessionRelays) dropTokensLocked(token string, frame *relayFrame) {
	delete(m.frames, token)
	delete(m.noticeFrames, frame.noticeToken())
}

func (m *sessionRelays) receiptLocked(record *relayRecord, identity *relayIdentity) {
	if identity.received {
		return
	}
	identity.received = true
	identity.open = true
	record.open++
	m.openReceipts++
	m.outcomes().received(identity.key.seq <= record.positions[identity.key.streamID].boundary)
}

func (m *sessionRelays) settleLocked(record *relayRecord, identity *relayIdentity, keep bool) {
	if identity.settled {
		return
	}
	identity.settled = true
	if record.done == nil {
		record.done = map[string]*seqRanges{}
	}
	done := record.done[identity.key.streamID]
	if done == nil {
		done = &seqRanges{}
		record.done[identity.key.streamID] = done
	}
	done.add(identity.key.seq)
	if !keep {
		m.dropIdentityLocked(record, identity)
	}
	m.floorReadDueLocked(record, identity.key.streamID, len(*done)+keptOn(record, identity.key.streamID))
}

func keptOn(record *relayRecord, streamID string) int {
	kept := 0
	for key, identity := range record.identities {
		if identity.settled && key.streamID == streamID {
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

func (m *sessionRelays) retireLocked(record *relayRecord, identity *relayIdentity) {
	identity.settled = true
	m.dropIdentityLocked(record, identity)
}

func (m *sessionRelays) heldLocked(record *relayRecord, identity *relayIdentity) bool {
	return record != nil && identity != nil && record.identities[identity.key] == identity
}

func (m *sessionRelays) replyCountedLocked(token *relayToken, record *relayRecord, identity *relayIdentity, reply string, live, edge, refused bool, reason string) {
	if record == nil || record.ended {
		return
	}
	if !token.is(relayTokenPublished | relayTokenUnsent) {
		token.state |= relayTokenProven
		m.sentLocked(record, identity, token.again)
	}
	m.publishedLocked(token)
	if reply == bus.RelayReplyProgress {
		return
	}
	if token.notice && identity != nil && (reply == bus.RelayReplyNak || reply == bus.RelayReplyDone) {
		identity.notices = slices.DeleteFunc(identity.notices, func(pending string) bool { return pending == token.name })
	}
	counting := identity != nil && !identity.completed && m.heldLocked(record, identity)
	switch {
	case refused && !token.notice:
		if counting {
			m.refusedLocked(identity, reason)
			if reply == bus.RelayReplyDone {
				m.closeReceiptLocked(record, identity)
				m.settleLocked(record, identity, true)
			}
		}
	case reply == bus.RelayReplyNak:
		m.nakLocked(identity, token, live)
		if !edge && identity != nil && identity.entry != 0 && token.entry == identity.entry {
			identity.entry = 0
		}
	case edge:
		if reply == bus.RelayReplyDone && counting {
			m.noticeSettledLocked(record, identity)
		}
	case reply == bus.RelayReplyReceived:
		m.firstAnswerLocked(record, identity, token)
		if counting && !token.notice {
			m.receiptLocked(record, identity)
		}
	case reply == bus.RelayReplyDone:
		if !token.is(relayTokenAnswered) {
			m.firstAnswerLocked(record, identity, token)
		}
		if identity == nil || identity.entry == 0 || token.entry != identity.entry {
			return
		}
		identity.entry = 0
		switch {
		case !counting:
		case token.notice:
			m.noticeSettledLocked(record, identity)
		default:
			m.completedLocked(record, identity)
		}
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
		if identity.settled && !identity.completed && m.heldLocked(record, identity) {
			identity.settled = false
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
	if identity != nil && !identity.acked {
		identity.nakPending = true
	}
}

func (m *sessionRelays) noticeSettledLocked(record *relayRecord, identity *relayIdentity) {
	identity.notices = nil
	m.refusedLocked(identity, refusalTooLarge)
	m.closeReceiptLocked(record, identity)
	m.settleLocked(record, identity, true)
}

func (m *sessionRelays) completedLocked(record *relayRecord, identity *relayIdentity) {
	m.receiptLocked(record, identity)
	identity.completed = true
	m.outcomes().count(outcomeDone)
	m.closeReceiptLocked(record, identity)
	m.settleLocked(record, identity, true)
	m.dropFinishedLocked(record, identity)
}

func finishedIdentity(identity *relayIdentity) bool {
	return identity.completed && identity.acked && (!identity.wantsReceipt || identity.receiptSent)
}

func (m *sessionRelays) dropFinishedLocked(record *relayRecord, identity *relayIdentity) {
	if finishedIdentity(identity) && m.heldLocked(record, identity) {
		m.dropIdentityLocked(record, identity)
	}
}

func (m *sessionRelays) acknowledgedLocked(record *relayRecord, identity *relayIdentity) {
	if identity == nil {
		return
	}
	identity.acked, identity.nakPending = true, false
	m.dropFinishedLocked(record, identity)
}

func (m *sessionRelays) acknowledgedOf(run *relayRun, streamID string, seq uint64) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	record := run.relay
	if record == nil || record.ended {
		return
	}
	if identity := record.identities[relayIdentityKey{streamID: streamID, seq: seq}]; identity != nil {
		m.closeReceiptLocked(record, identity)
		m.settleLocked(record, identity, true)
		m.acknowledgedLocked(record, identity)
	}
}

// receiverSeenLocked closes the open client entries of a session whose delivery receiver changed:
// a new client instance holds none of the old one's entries, so their answers never come.
func (m *sessionRelays) receiverSeenLocked(record *relayRecord, receiver string) {
	if record == nil || record.ended || receiver == "" {
		return
	}
	if record.receiver != "" && record.receiver != receiver {
		for _, identity := range record.identities {
			identity.entry = 0
		}
	}
	record.receiver = receiver
}

func (m *sessionRelays) roleReceiptDueLocked(identity *relayIdentity, folded, notice, withheld bool) bool {
	if identity == nil {
		return !notice && !withheld && !folded
	}
	return identity.completed && !identity.receiptSent
}

func (m *sessionRelays) receiptSettled(record *relayRecord, identity *relayIdentity) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	if identity == nil || identity.receiptSent {
		return
	}
	identity.receiptSent = true
	m.dropFinishedLocked(record, identity)
}

func (m *sessionRelays) closeReceiptLocked(record *relayRecord, identity *relayIdentity) {
	if identity.open {
		identity.open = false
		record.open--
		m.openReceipts--
	}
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
	switch {
	case identity == nil:
		return
	case identity.settled:
		if acked {
			m.acknowledgedLocked(record, identity)
		}
		return
	}
	m.refusedLocked(identity, reason)
	if acked {
		m.settleLocked(record, identity, false)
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
	token.sessionID, token.relay, token.identity, token.receipt = frame.run.sessionID, frame.relay, frame.identity, frame.receipt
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
		if !identity.settled && (len(identity.notices) > 0 || identity.noticeEvicted) {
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
			if !identity.received && owedNow(identity, unseen) {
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
