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
	id             string
	sessionID      string
	owner          *relayRun
	ending, ended  bool
	endCause       relayCancelReason
	cause          relayStartCause
	started        bool
	positions      map[string]relayPositions
	gain           *bindEvidence
	move           relayMoveJudgment
	identities     map[relayIdentityKey]*relayIdentity
	done           map[string]*seqRanges
	noticeDone     map[relayIdentityKey]bool
	generation     time.Time
	pending        relayConsumerFloor
	floorReadAt    time.Time
	endFloorRead   context.CancelFunc
	open, awaiting int
}

type relayPositions struct {
	boundary, priorDelivered uint64
}

type relayReceipt struct {
	sessionID string
	relay     *relayRecord
	identity  *relayIdentity
	notice    bool
	naked     bool
}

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
	key                      relayIdentityKey
	storedAt                 time.Time
	sends                    int
	received, open, awaiting bool
	nakPending               bool
	refused                  bool
	noticePending            bool
	settled, settledByNotice bool
	forgotten                []string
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
	for key := range record.noticeDone {
		if start.StreamID != "" && key.streamID != start.StreamID || key.seq <= start.AckFloor {
			delete(record.noticeDone, key)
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

func (record *relayRecord) floorPassedLocked(key relayIdentityKey) {
	floor := record.pending
	if floor.created.IsZero() || key.streamID != floor.streamID || key.seq <= max(floor.delivered, floor.ackFloor) {
		return
	}
	if done := record.done[key.streamID]; done != nil {
		done.dropThrough(floor.ackFloor)
	}
	for settled := range record.noticeDone {
		if settled.streamID == key.streamID && settled.seq <= floor.ackFloor {
			delete(record.noticeDone, settled)
		}
	}
	record.pending = relayConsumerFloor{}
}

func (record *relayRecord) identityLocked(key relayIdentityKey) *relayIdentity {
	record.floorPassedLocked(key)
	if identity, ok := record.identities[key]; ok {
		return identity
	}
	refused := false
	if done := record.done[key.streamID]; done != nil && done.contains(key.seq) {
		if !record.noticeDone[key] {
			return nil
		}
		delete(record.noticeDone, key)
		refused = true
	}
	if record.identities == nil {
		record.identities = map[relayIdentityKey]*relayIdentity{}
	}
	identity := &relayIdentity{key: key, refused: refused}
	record.identities[key] = identity
	return identity
}

func (m *sessionRelays) frameRecordedLocked(frame *relayFrame, msg bus.SessionMessage) {
	record := frame.relay
	if record == nil || record.ended {
		return
	}
	identity := record.identityLocked(relayIdentityKey{streamID: frame.streamID, seq: frame.streamSeq})
	if identity == nil {
		frame.again = true
		return
	}
	if identity.storedAt.IsZero() {
		identity.storedAt = msg.StoredAt
	}
	switch {
	case identity.nakPending:
		identity.nakPending, frame.afterNak = false, true
	case identity.sends > 0 || msg.Delivered > 1 || frame.streamSeq <= record.positions[frame.streamID].priorDelivered:
		frame.again = true
	}
	frame.identity = identity
}

func (m *sessionRelays) framePublished(frame *relayFrame) {
	if frame.relay == nil {
		return
	}
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	record, identity := frame.relay, frame.identity
	if record.ended {
		return
	}
	if identity != nil {
		identity.sends++
		if !identity.received && !identity.settled && !identity.awaiting {
			identity.awaiting = true
			record.awaiting++
			m.awaitingReceipts++
		}
	}
	m.outcomes().sent(frame.again)
}

func (m *sessionRelays) framePublishFailed(run *relayRun, token string, frame *relayFrame) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	delete(m.frames, token)
	delete(m.noticeFrames, frame.noticeToken())
	delete(run.outstanding, token)
	if identity := frame.identity; frame.afterNak && identity != nil && !identity.settled {
		identity.nakPending = true
	}
}

func (m *sessionRelays) receiptLocked(record *relayRecord, identity *relayIdentity) {
	if identity.received {
		return
	}
	identity.received = true
	m.stopAwaitingLocked(record, identity)
	identity.open = true
	record.open++
	m.openReceipts++
	m.outcomes().received(identity.key.seq <= record.positions[identity.key.streamID].boundary)
}

func (m *sessionRelays) stopAwaitingLocked(record *relayRecord, identity *relayIdentity) {
	if identity.awaiting {
		identity.awaiting = false
		record.awaiting--
		m.awaitingReceipts--
	}
}

func (m *sessionRelays) settleLocked(record *relayRecord, identity *relayIdentity) {
	if identity.settled {
		return
	}
	m.retireLocked(record, identity)
	if record.done == nil {
		record.done = map[string]*seqRanges{}
	}
	done := record.done[identity.key.streamID]
	if done == nil {
		done = &seqRanges{}
		record.done[identity.key.streamID] = done
	}
	done.add(identity.key.seq)
	m.floorReadDueLocked(record, identity.key.streamID, len(*done))
}

func (m *sessionRelays) floorReadDueLocked(record *relayRecord, streamID string, ranges int) {
	if m.doneRangesBound == 0 || ranges <= m.doneRangesBound || record.endFloorRead != nil ||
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
	m.stopAwaitingLocked(record, identity)
	for _, token := range identity.forgotten {
		delete(m.forgotten, token)
	}
	identity.forgotten = nil
	delete(record.identities, identity.key)
}

func (m *sessionRelays) replyCountedLocked(record *relayRecord, identity *relayIdentity, reply string, notice, withheld bool, reason string) {
	if record == nil || record.ended {
		return
	}
	if identity != nil && identity.settled {
		identity = nil
	}
	switch {
	case notice:
		m.noticeAnsweredLocked(record, identity, reply)
	case withheld:
		if identity == nil {
			return
		}
		m.refusedLocked(identity, reason)
		if reply == bus.RelayReplyDone {
			m.settleLocked(record, identity)
		}
	case reply == bus.RelayReplyNak:
		m.outcomes().count(outcomeNak)
		if identity != nil {
			identity.nakPending = true
		}
	case reply == bus.RelayReplyReceived:
		if identity != nil {
			m.receiptLocked(record, identity)
		}
	case reply == bus.RelayReplyDone:
		if identity == nil {
			return
		}
		m.receiptLocked(record, identity)
		m.outcomes().count(outcomeDone)
		m.closeReceiptLocked(record, identity)
		m.settleLocked(record, identity)
	}
}

func (m *sessionRelays) noticeAnsweredLocked(record *relayRecord, identity *relayIdentity, reply string) {
	switch reply {
	case bus.RelayReplyNak:
		m.outcomes().count(outcomeNak)
		if identity != nil {
			identity.nakPending, identity.noticePending = true, false
		}
	case bus.RelayReplyDone:
		if identity == nil {
			return
		}
		identity.settledByNotice = true
		m.refusedLocked(identity, refusalTooLarge)
		m.closeReceiptLocked(record, identity)
		m.settleLocked(record, identity)
		if record.noticeDone == nil {
			record.noticeDone = map[relayIdentityKey]bool{}
		}
		record.noticeDone[identity.key] = true
	}
}

func (m *sessionRelays) handedAgainLocked(record *relayRecord, identity *relayIdentity) *relayIdentity {
	if record == nil || record.ended || identity == nil || !identity.settledByNotice {
		return identity
	}
	again := record.identityLocked(identity.key)
	if again == nil {
		return identity
	}
	if again.storedAt.IsZero() {
		again.storedAt = identity.storedAt
	}
	return again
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
	if identity == nil {
		return
	}
	m.refusedLocked(identity, reason)
	if acked {
		m.settleLocked(record, identity)
	}
}

func (m *sessionRelays) noticeSent(run *relayRun, streamID string, msg bus.SessionMessage) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	if _, identity := m.messageIdentityLocked(run, streamID, msg); identity != nil {
		identity.noticePending = true
	}
}

func (m *sessionRelays) messageIdentityLocked(run *relayRun, streamID string, msg bus.SessionMessage) (*relayRecord, *relayIdentity) {
	record := run.relay
	if record == nil || record.ended {
		return nil, nil
	}
	identity := record.identityLocked(relayIdentityKey{streamID: streamID, seq: msg.StreamSeq})
	if identity != nil && identity.storedAt.IsZero() {
		identity.storedAt = msg.StoredAt
	}
	return record, identity
}

func (m *sessionRelays) forgetFrameLocked(token string, frame *relayFrame) {
	delete(m.frames, token)
	delete(m.noticeFrames, frame.noticeToken())
	m.forgottenLocked(token, frame)
}

func (m *sessionRelays) forgottenLocked(token string, frame *relayFrame) {
	identity := frame.identity
	if frame.relay == nil || frame.relay.ended || identity == nil || identity.settled {
		return
	}
	if m.forgotten == nil {
		m.forgotten = map[string]relayReceipt{}
	}
	m.forgotten[token] = relayReceipt{sessionID: frame.run.sessionID, relay: frame.relay, identity: identity}
	identity.forgotten = append(identity.forgotten, token)
	if notice := frame.noticeToken(); notice != "" {
		m.forgotten[notice] = relayReceipt{sessionID: frame.run.sessionID, relay: frame.relay, identity: identity, notice: true}
		identity.forgotten = append(identity.forgotten, notice)
	}
	if drop := len(identity.forgotten) - relayForgottenTokensKept; drop > 0 {
		for _, old := range identity.forgotten[:drop] {
			delete(m.forgotten, old)
		}
		identity.forgotten = slices.Delete(identity.forgotten, 0, drop)
	}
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
	m.awaitingReceipts -= record.awaiting
	for _, identity := range record.identities {
		if identity.noticePending {
			m.refusedLocked(identity, refusalTooLarge)
		}
		for _, token := range identity.forgotten {
			delete(m.forgotten, token)
		}
	}
	delete(m.records, record)
	record.identities, record.done, record.noticeDone, record.open, record.awaiting = nil, nil, nil, 0, 0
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
	return m.awaitingReceipts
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
	for record := range m.records {
		var first time.Time
		for _, identity := range record.identities {
			if identity.sends > 0 && (first.IsZero() || identity.storedAt.Before(first)) {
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

func relayAnswerOf(msg *nats.Msg, reply string) (withheld bool, reason string) {
	switch {
	case msg.Header == nil:
		return false, ""
	case msg.Header.Get(relayHeaderAnswer) == relayAnswerWithheld:
		return true, msg.Header.Get(relayHeaderAnswerReason)
	case reply == bus.RelayReplyDone && msg.Header.Get(relayHeaderWithheld) == "true":
		return true, metrics.Other
	}
	return false, ""
}
