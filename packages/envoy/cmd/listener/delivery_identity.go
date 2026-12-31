package main

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sort"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nuid"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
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
	done           map[string]*settledRanges
	generation     time.Time
	pending        relayConsumerFloor
	floorReadAt    time.Time
	endFloorRead   context.CancelFunc
	open, awaiting int
	expiry         relayExpiry
	withheld       []forwardedReply
	superseded     bool
}

type settledRanges struct {
	all, answered, withheld, taken seqRanges
}

type relayPositions struct {
	boundary, priorDelivered uint64
}

// relayReceipt is what a reply token stands for. handedOut says that the consumer can have handed its message out
// beside this sending, heard that the host has answered under the token, and withheld that a socket's answer settled
// the message first.
type relayReceipt struct {
	sessionID string
	relay     *relayRecord
	identity  *relayIdentity
	copied    countedDelivery
	delivery  session.ExpiryDelivery
	mail      session.ExpiryCandidate
	sending   uint64
	sentAt    time.Time
	handedOut bool
	notice    bool
	heard     bool
	withheld  bool
}

func (f *relayFrame) counted() countedDelivery {
	return countedDelivery{streamSeq: f.streamSeq, subject: f.subject, role: f.role,
		session: f.run.sessionID, deliveryCount: f.delivered}
}

func (f *relayFrame) receiptOf(notice bool) relayReceipt {
	return relayReceipt{sessionID: f.run.sessionID, relay: f.relay, identity: f.identity, copied: f.counted(), delivery: f.delivery, mail: f.mail,
		sending: f.sending, sentAt: f.sentAt, handedOut: f.handedOut, notice: notice, heard: f.answered}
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
	subject                  string
	role                     string
	sends                    int
	received, open, awaiting bool
	nakPending               bool
	refused                  bool
	settled                  bool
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

func (r *seqRanges) add(seq uint64) { r.addWithin(seq, 0) }

func (r *seqRanges) addWithin(seq uint64, bound int) { r.join(seqRange{first: seq, last: seq}, bound) }

// join adds span whole. One that touches no range held is let go where bound, if it is not 0, is reached.
func (r *seqRanges) join(span seqRange, bound int) {
	ranges := *r
	from := sort.Search(len(ranges), func(i int) bool { return ranges[i].last+1 >= span.first })
	to := sort.Search(len(ranges), func(i int) bool { return ranges[i].first > span.last+1 })
	if from < to {
		span.first, span.last = min(span.first, ranges[from].first), max(span.last, ranges[to-1].last)
	} else if bound != 0 && len(ranges) >= bound {
		return
	}
	*r = slices.Replace(ranges, from, to, span)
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
	case relayCancelNotOurs, relayCancelSessionGone, relayCancelListenerStopping, relayCancelTermEnded:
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

func (m *sessionRelays) relayStarted(run *relayRun, start bus.SessionConsumerStart) (publish func()) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	record := run.relay
	if record == nil || record.ended {
		return func() {}
	}
	first := !record.started
	if record.positions == nil {
		record.positions = map[string]relayPositions{}
	}
	position, seen := record.positions[start.StreamID]
	logged := position.boundary
	if first {
		logged = start.LastSeq
	}
	if !seen || start.Created || start.Redeliver {
		position.boundary = max(position.boundary, start.LastSeq)
	}
	if start.Redeliver && !start.Created {
		position.boundary = max(position.boundary, start.PriorDelivered)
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
	record.startExpiryLocked(start, m.clk().Now())
	for other := range m.records {
		if other.sessionID == record.sessionID {
			other.superseded = other != record
		}
	}
	for _, stop := range m.stops[record.sessionID] {
		stop.startedLocked(record)
	}
	record.generation, record.pending = start.CreatedAt, relayConsumerFloor{}
	m.leaveAnswersLocked(record)
	for streamID := range record.done {
		if start.StreamID != "" && streamID != start.StreamID {
			delete(record.done, streamID)
			continue
		}
		m.dropPassedLocked(record, streamID, start.AckFloor)
	}
	captured := relayStartRecord{sessionID: record.sessionID, relayID: record.id, runID: run.id, cause: record.cause, lastSeq: start.LastSeq, move: record.move}
	boundary, gained := position.boundary, record.gain != nil
	return func() {
		if first {
			if gained {
				m.startRecordHold(captured)
			}
			m.log.relayStart(captured)
		}
		switch {
		case start.Created:
			m.log.boundaryRead(relayEventConsumerRecreated, captured, boundary)
		case boundary > logged:
			m.log.boundaryRead(relayEventBoundaryRaised, captured, boundary)
		}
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
	if record.done[key.streamID] != nil {
		m.leaveAnswersLocked(record)
		m.dropPassedLocked(record, key.streamID, floor.ackFloor)
	}
	record.pending = relayConsumerFloor{}
}

func (m *sessionRelays) identityLocked(record *relayRecord, key relayIdentityKey) *relayIdentity {
	m.floorPassedLocked(record, key)
	if identity, ok := record.identities[key]; ok {
		return identity
	}
	if done := record.done[key.streamID]; done != nil && done.all.contains(key.seq) {
		return nil
	}
	if record.identities == nil {
		record.identities = map[relayIdentityKey]*relayIdentity{}
	}
	identity := &relayIdentity{key: key}
	record.identities[key] = identity
	return identity
}

func (m *sessionRelays) frameRecordedLocked(frame *relayFrame, msg bus.SessionMessage) {
	record := frame.relay
	if record == nil || record.ended {
		return
	}
	identity := m.identityLocked(record, relayIdentityKey{streamID: frame.streamID, seq: frame.streamSeq})
	if identity == nil {
		frame.again = true
		return
	}
	if identity.storedAt.IsZero() {
		identity.storedAt = msg.StoredAt
	}
	identity.subject, identity.role = frame.subject, frame.role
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
	m.outcomes().sent(frame.counted(), frame.again)
}

func (m *sessionRelays) framePublishFailed(frame *relayFrame) {
	if !frame.afterNak {
		return
	}
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	if identity := frame.identity; identity != nil && !identity.settled {
		identity.nakPending = true
	}
}

func (m *sessionRelays) receiptLocked(record *relayRecord, identity *relayIdentity, delivered uint64) {
	if identity.received {
		return
	}
	identity.received = true
	m.stopAwaitingLocked(record, identity)
	identity.open = true
	record.open++
	m.openReceipts++
	m.outcomes().received(identity.delivery(record, delivered), identity.key.seq <= record.positions[identity.key.streamID].boundary)
}

func (identity *relayIdentity) delivery(record *relayRecord, delivered uint64) countedDelivery {
	return countedDelivery{streamSeq: identity.key.seq, subject: identity.subject, role: identity.role,
		session: record.sessionID, deliveryCount: delivered}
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
	done := record.settledOn(identity.key.streamID)
	done.all.add(identity.key.seq)
	m.floorReadDueLocked(record, identity.key.streamID, len(done.all))
}

func (m *sessionRelays) answeredLocked(sessionID string, key session.ExpiryKey, records ...*relayRecord) {
	for _, record := range records {
		if !record.ended {
			record.settledOn(key.StreamID).answered.addWithin(key.Sequence, m.doneRangesBound)
			continue
		}
		m.leaveAnswerLocked(sessionID, key.StreamID, seqRange{first: key.Sequence, last: key.Sequence}, m.doneRangesBound)
	}
	for _, stop := range m.stops[sessionID] {
		stop.answeredLocked(key)
	}
}

func (m *sessionRelays) withheldLocked(record *relayRecord, streamID string, seq uint64) {
	if record == nil || record.ended {
		return
	}
	if done := record.done[streamID]; done != nil && done.all.contains(seq) {
		done.withheld.addWithin(seq, m.doneRangesBound)
	}
}

func (record *relayRecord) settledOn(streamID string) *settledRanges {
	if record.done == nil {
		record.done = map[string]*settledRanges{}
	}
	if record.done[streamID] == nil {
		record.done[streamID] = &settledRanges{}
	}
	return record.done[streamID]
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

func (m *sessionRelays) replyCountedLocked(receipt relayReceipt, reply string, withheld bool, reason string) {
	if selectedControl == "outcomes-reopened" {
		m.replyCountedLockedControlOutcomesReopened(receipt, reply, withheld, reason)
		return
	}
	if selectedControl == "outcomes-twice" {
		m.replyCountedLockedControlOutcomesTwice(receipt, reply, withheld, reason)
		return
	}
	record, identity, delivered := receipt.relay, receipt.identity, receipt.copied.deliveryCount
	if record == nil || record.ended {
		return
	}
	if identity != nil && identity.settled && (!receipt.withheld || receipt.heard) {
		identity = nil
	}
	if withheld {
		if identity == nil {
			return
		}
		m.refusedLocked(record, identity, reason, delivered)
		if reply == bus.RelayReplyDone {
			m.settleLocked(record, identity)
		}
		return
	}
	if identity != nil && identity.settled && reply != bus.RelayReplyDone {
		identity.settled = false
		record.identities[identity.key] = identity
	}
	switch reply {
	case bus.RelayReplyNak:
		m.outcomes().nak(receipt.copied)
		if identity != nil {
			identity.nakPending = true
		}
	case bus.RelayReplyReceived:
		if identity != nil {
			m.receiptLocked(record, identity, delivered)
		}
	case bus.RelayReplyDone:
		if identity == nil {
			return
		}
		m.receiptLocked(record, identity, delivered)
		m.outcomes().done(identity.delivery(record, delivered))
		if identity.open {
			identity.open = false
			record.open--
			m.openReceipts--
		}
		m.settleLocked(record, identity)
	}
}

func (m *sessionRelays) refusalCountedLocked(receipt relayReceipt, reason string) {
	record, identity := receipt.relay, receipt.identity
	if record == nil || record.ended || identity == nil || identity.settled {
		return
	}
	m.refusedLocked(record, identity, reason, receipt.copied.deliveryCount)
}

func (m *sessionRelays) refusedLocked(record *relayRecord, identity *relayIdentity, reason string, delivered uint64) {
	if identity.refused {
		return
	}
	identity.refused = true
	m.outcomes().refused(identity.delivery(record, delivered), reason)
}

func (m *sessionRelays) refuse(run *relayRun, streamID string, msg bus.SessionMessage, role, reason string, acked bool) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	record := run.relay
	if record == nil || record.ended {
		return
	}
	identity := m.identityLocked(record, relayIdentityKey{streamID: streamID, seq: msg.StreamSeq})
	if identity == nil {
		return
	}
	if identity.storedAt.IsZero() {
		identity.storedAt = msg.StoredAt
	}
	if identity.subject == "" {
		identity.subject, identity.role = msg.Subject, role
	}
	m.refusedLocked(record, identity, reason, msg.Delivered)
	if acked {
		m.settleLocked(record, identity)
		m.withheldLocked(record, streamID, msg.StreamSeq)
	}
}

func (m *sessionRelays) forgottenLocked(token string, frame *relayFrame) {
	identity := frame.identity
	if frame.relay == nil || frame.relay.ended || identity == nil || identity.settled {
		return
	}
	if m.forgotten == nil {
		m.forgotten = map[string]relayReceipt{}
	}
	receipt := frame.receiptOf(false)
	receipt.handedOut = true
	m.forgotten[token] = receipt
	identity.forgotten = append(identity.forgotten, token)
	if notice := frame.noticeToken(); notice != "" {
		receipt.notice = true
		m.forgotten[notice] = receipt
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
		for _, token := range identity.forgotten {
			delete(m.forgotten, token)
		}
	}
	for _, kept := range record.withheld {
		delete(m.forgotten, kept.subject)
	}
	delete(m.records, record)
	m.leaveAnswersLocked(record)
	record.identities, record.done, record.withheld, record.open, record.awaiting = nil, nil, nil, 0, 0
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

func relayAnswerOf(msg *nats.Msg) (withheld bool, reason string) {
	if msg.Header == nil || msg.Header.Get(relayHeaderAnswer) != relayAnswerWithheld {
		return false, ""
	}
	return true, msg.Header.Get(relayHeaderAnswerReason)
}

func namesEarlierSending(answer *nats.Msg, last uint64) bool {
	named, err := strconv.ParseUint(answer.Header.Get(relayHeaderSending), 10, 64)
	return err == nil && named < last
}

func (m *sessionRelays) replyCountedLockedControlOutcomesReopened(receipt relayReceipt, reply string, withheld bool, reason string) {
	record, identity, delivered := receipt.relay, receipt.identity, receipt.copied.deliveryCount
	if record == nil || record.ended {
		return
	}
	if identity != nil && identity.settled && (!receipt.withheld || receipt.heard) {
		identity = nil
	}
	if withheld {
		if identity == nil {
			return
		}
		m.refusedLocked(record, identity, reason, delivered)
		if reply == bus.RelayReplyDone {
			m.settleLocked(record, identity)
		}
		return
	}
	switch reply {
	case bus.RelayReplyNak:
		m.outcomes().nak(receipt.copied)
		if identity != nil {
			identity.nakPending = true
		}
	case bus.RelayReplyReceived:
		if identity != nil {
			m.receiptLocked(record, identity, delivered)
		}
	case bus.RelayReplyDone:
		if identity == nil {
			return
		}
		m.receiptLocked(record, identity, delivered)
		m.outcomes().done(identity.delivery(record, delivered))
		if identity.open {
			identity.open = false
			record.open--
			m.openReceipts--
		}
		m.settleLocked(record, identity)
	}
}

func (m *sessionRelays) replyCountedLockedControlOutcomesTwice(receipt relayReceipt, reply string, withheld bool, reason string) {
	record, identity, delivered := receipt.relay, receipt.identity, receipt.copied.deliveryCount
	if record == nil || record.ended {
		return
	}
	if identity != nil && identity.settled && !receipt.withheld {
		identity = nil
	}
	if withheld {
		if identity == nil {
			return
		}
		m.refusedLocked(record, identity, reason, delivered)
		if reply == bus.RelayReplyDone {
			m.settleLocked(record, identity)
		}
		return
	}
	if identity != nil && identity.settled && reply != bus.RelayReplyDone {
		identity.settled = false
		record.identities[identity.key] = identity
	}
	switch reply {
	case bus.RelayReplyNak:
		m.outcomes().nak(receipt.copied)
		if identity != nil {
			identity.nakPending = true
		}
	case bus.RelayReplyReceived:
		if identity != nil {
			m.receiptLocked(record, identity, delivered)
		}
	case bus.RelayReplyDone:
		if identity == nil {
			return
		}
		m.receiptLocked(record, identity, delivered)
		m.outcomes().done(identity.delivery(record, delivered))
		if identity.open {
			identity.open = false
			record.open--
			m.openReceipts--
		}
		m.settleLocked(record, identity)
	}
}
