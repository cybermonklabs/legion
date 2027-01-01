package main

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nuid"
)

const relayForgottenTokensKept = 4

const relayDoneRangesBound = 256

const relayAcknowledgedKept = 1024

const relayFloorReadInterval = contracts.SessionHeartbeat

type relayRecord struct {
	id            string
	sessionID     string
	owner         *relayRun
	looks         *relayLooks
	ending, ended bool
	endCause      relayCancelReason
	cause         relayStartCause
	started       bool
	positions     map[string]relayPositions
	gain          *bindEvidence
	move          relayMoveJudgment
	identities    map[relayIdentityKey]*relayIdentity
	receipting    map[relayIdentityKey]*relayIdentity
	unacked       map[relayIdentityKey]bool
	stream        string
	streamRetired bool
	done          map[string]*settledRanges
	consumer      relayConsumer
	gapStream     string
	gaps          []relayStartGap
	pending       relayConsumerFloor
	floorStream   string
	floor         uint64
	floorReadAt   time.Time
	endFloorRead  context.CancelFunc
	open          int
	receiver      string
	expiry        relayExpiry
	withheld      []forwardedReply
	superseded    bool
}

type settledRanges struct {
	all, answered, withheld, taken seqRanges
}

type relayStartGap struct {
	position, first uint64
}

func (g relayStartGap) holds(other relayStartGap) bool {
	return g.position <= other.position && g.first >= other.first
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
	copied    countedDelivery
	sending   relaySending
	notice    bool
	again     bool
	state     relayTokenState
	entry     uint32
}

func (t *relayToken) is(state relayTokenState) bool { return t.state&state != 0 }

type relaySending struct {
	delivery  session.ExpiryDelivery
	mail      session.ExpiryCandidate
	number    uint64
	at        time.Time
	handedOut bool
	heard     bool
	withheld  bool
}

func (f *relayFrame) sendingNow() relaySending {
	return relaySending{delivery: f.delivery, mail: f.mail, number: f.sending, at: f.sentAt, handedOut: f.handedOut, heard: f.heard}
}

type relayConsumer struct {
	name     string
	created  time.Time
	streamID string
}

func (f *relayFrame) counted() countedDelivery {
	return countedDelivery{streamSeq: f.streamSeq, subject: f.subject, role: f.role,
		session: f.run.sessionID, deliveryCount: f.delivered}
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
	key            relayIdentityKey
	storedAt       time.Time
	phase          relayPhase
	sends          int
	receipt        relayReceiptMark
	role           relayRoleState
	roleReceipt    *relayRoleReceipt
	nakPending     bool
	refused        bool
	notices        []*relayToken
	entry, entries uint32
	forgotten      []*relayToken
	lastCopySent   bool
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
	case relayCancelNotOurs, relayCancelSessionGone, relayCancelListenerStopping, relayCancelTermEnded, relayCancelPathElsewhere:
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
		record.looks = m.looks.relayBegins(sessionID, record.id)
	}
	joined := record.owner != nil
	record.owner, run.relay = run, record
	return record, joined
}

func (m *sessionRelays) recordRelayStart(run *relayRun, start bus.SessionConsumerStart) (started bus.SessionConsumerStart, publish func()) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	record := run.relay
	if record == nil || record.ended {
		return start, func() {}
	}
	first := !record.started
	if record.positions == nil {
		record.positions = map[string]relayPositions{}
	}
	position, seen := record.positions[start.StreamID]
	before := position.boundary
	if first {
		before = start.LastSeq
	}
	if !seen {
		position.boundary = start.LastSeq
	}
	if start.Redeliver && !start.Created {
		position.boundary = max(position.boundary, start.LastSeq, start.PriorDelivered)
	}
	made, recreations := m.looks.relayStarts(record.looks, start)
	for _, create := range made {
		kept := create.CreatedAt.Equal(start.CreatedAt)
		if kept {
			start.PriorCreated, start.PriorSent = create.PriorCreated, create.PriorSent
		}
		switch {
		case create.StreamID == start.StreamID:
			position.boundary = max(position.boundary, create.LastSeq)
			position.priorDelivered = max(position.priorDelivered, create.PriorDelivered, create.LostDelivered)
		case kept:
			position.boundary = max(position.boundary, start.LastSeq)
		}
	}
	record.holdGaps(&start, made)
	position.priorDelivered = max(position.priorDelivered, start.PriorDelivered, start.LostDelivered)
	record.positions[start.StreamID] = position
	ran := relayRan{relayID: record.id, runID: run.id, lastSeq: start.LastSeq, boundary: position.boundary}
	for i, recreation := range recreations {
		if recreation.created.Equal(start.CreatedAt) && recreation.streamID != start.StreamID {
			recreations[i].streamID, recreations[i].lastSeq, recreations[i].read = start.StreamID, start.LastSeq, true
		}
	}
	for i, recreation := range ran.writes(recreations) {
		recreations[i] = record.onItsStream(recreation)
	}
	m.looks.relayRan(record.looks, ran)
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
	record.consumer, record.pending = relayConsumer{name: start.Name, created: start.CreatedAt, streamID: start.StreamID}, relayConsumerFloor{}
	if start.StreamID != "" {
		m.streamLeftLocked(record, start.StreamID)
		record.floorLearned(start.StreamID, start.AckFloor)
	}
	m.streamStartedLocked(start.StreamID)
	m.leaveAnswersLocked(record)
	for streamID := range record.done {
		if start.StreamID != "" && streamID != start.StreamID {
			delete(record.done, streamID)
			continue
		}
		m.dropPassedLocked(record, streamID, start.AckFloor)
	}
	for key, identity := range record.identities {
		if start.StreamID != "" && key.streamID != start.StreamID || key.seq <= start.AckFloor {
			m.floorReadLocked(record, identity)
		}
	}
	record.unacked = nil
	captured := relayStartRecord{sessionID: record.sessionID, relayID: record.id, runID: run.id, cause: record.cause, lastSeq: start.LastSeq, move: record.move}
	boundary, gained := position.boundary, record.gain != nil
	return start, func() {
		if first {
			if gained {
				m.startRecordHold(captured)
			}
			m.log.relayStart(captured)
		}
		m.log.consumersRecreated(recreations)
		if !start.Created && start.StreamID != "" && boundary > before {
			m.log.boundaryRaised(captured, boundary)
		}
	}
}

func (r *relayRecord) onItsStream(recreation relayRecreation) relayRecreation {
	if position, seen := r.positions[recreation.streamID]; seen {
		recreation.boundary = position.boundary
	}
	return recreation
}

func (r *relayRecord) holdGaps(start *bus.SessionConsumerStart, made []bus.SessionConsumerStart) {
	if start.StreamID == "" {
		return
	}
	if r.gapStream != start.StreamID {
		r.gapStream, r.gaps = start.StreamID, nil
	}
	for _, from := range made {
		r.holdGap(from)
	}
	r.holdGap(*start)
	start.Gap = len(r.gaps) > 0
}

func (r *relayRecord) holdGap(start bus.SessionConsumerStart) {
	gap := relayStartGap{position: start.GapFloor(), first: start.FirstSeq}
	if !start.Gap || start.StreamID != r.gapStream || slices.ContainsFunc(r.gaps, func(held relayStartGap) bool { return held.holds(gap) }) {
		return
	}
	r.gaps = append(slices.DeleteFunc(r.gaps, gap.holds), gap)
}

func (m *sessionRelays) startNotice(run *relayRun, start bus.SessionConsumerStart) (*expiryNotice, relayStartGap) {
	if !start.Gap {
		return nil, relayStartGap{}
	}
	gaps, held := []relayStartGap{{position: start.GapFloor(), first: start.FirstSeq}}, false
	m.framesMu.Lock()
	if held = run.relay != nil && start.StreamID != "" && run.relay.gapStream == start.StreamID; held {
		gaps = slices.Clone(run.relay.gaps)
	}
	m.framesMu.Unlock()
	gaps = slices.DeleteFunc(gaps, func(gap relayStartGap) bool {
		return !m.frontGap(run.sessionID, start.StreamID, gap.position, gap.first, nil)
	})
	if held {
		m.framesMu.Lock()
		run.relay.gaps = gaps
		m.framesMu.Unlock()
	}
	if len(gaps) == 0 {
		return nil, relayStartGap{}
	}
	front := slices.MaxFunc(gaps, func(a, b relayStartGap) int { return cmp.Compare(a.first, b.first) })
	entry, _ := m.sessions.Get(run.sessionID)
	return &expiryNotice{key: session.ExpiryKey{StreamID: session.FrontKeyStream(start.StreamID), Sequence: front.first - 1}, confirms: entry.ConfirmsGap, front: true}, front
}

func (m *sessionRelays) startRecordHold(r relayStartRecord) {
	point := observationPoint{SessionID: r.sessionID, RelayID: r.relayID, RunID: r.runID, BindID: r.move.bind.bindID, Acquisition: r.move.bind.acquisition}
	observeRelayStartBeforeRecord(m.ctx, point)
	if m.beforeStartRecord != nil {
		m.beforeStartRecord(point)
	}
}

func (c relayConsumer) matches(floor relayConsumerFloor) bool {
	return c.streamID != "" && c.streamID == floor.streamID && c.created.Equal(floor.created)
}

func (m *sessionRelays) floorOffered(run *relayRun, floor relayConsumerFloor) {
	if floor.created.IsZero() {
		return
	}
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	record := run.relay
	if record == nil || record.ended || !record.pending.created.IsZero() || !record.consumer.matches(floor) {
		return
	}
	record.pending = floor
}

func (m *sessionRelays) floorPassedLocked(record *relayRecord, key relayIdentityKey) {
	floor := record.pending
	if floor.created.IsZero() || key.streamID != floor.streamID || key.seq <= max(floor.delivered, floor.ackFloor) {
		return
	}
	record.floorLearned(key.streamID, floor.ackFloor)
	if record.done[key.streamID] != nil {
		m.leaveAnswersLocked(record)
		m.dropPassedLocked(record, key.streamID, floor.ackFloor)
	}
	for settled, identity := range record.identities {
		if settled.streamID == key.streamID && settled.seq <= floor.ackFloor {
			m.floorReadLocked(record, identity)
		}
	}
	record.dropUnackedLocked(func(dropped relayIdentityKey) bool {
		return dropped.streamID == key.streamID && dropped.seq <= floor.ackFloor
	})
	record.pending = relayConsumerFloor{}
}

func (r *relayRecord) floorLearned(streamID string, floor uint64) {
	if streamID != r.floorStream {
		r.floorStream, r.floor = streamID, 0
	}
	r.floor = max(r.floor, floor)
}

func floorDrops(identity *relayIdentity) bool {
	return identity.phase.completed() || identity.phase.settled() && identity.entry == 0
}

func (m *sessionRelays) floorReadLocked(record *relayRecord, identity *relayIdentity) {
	if floorDrops(identity) {
		m.dropAfterReceiptCheckLocked(record, identity)
	}
}

func (r *relayRecord) dropUnackedLocked(gone func(relayIdentityKey) bool) {
	maps.DeleteFunc(r.unacked, func(key relayIdentityKey, _ bool) bool { return gone(key) })
}

func (m *sessionRelays) streamLeftLocked(record *relayRecord, next string) {
	if record.stream == next {
		return
	}
	if record.streamRetired {
		for key, identity := range record.identities {
			if key.streamID == record.stream {
				m.dropAfterReceiptCheckLocked(record, identity)
			}
		}
	}
	record.stream, record.streamRetired = next, false
}

func (r *relayRecord) replacedLocked(identity *relayIdentity) bool {
	return r.streamRetired && identity.key.streamID == r.stream
}

func (r *relayRecord) streamGoneLocked(streamID string) bool {
	return r.stream != "" && (r.streamRetired || streamID != r.stream)
}

func (r *relayRecord) stillFramesLocked(streamID string) bool {
	return streamID == r.stream && !r.owner.returned
}

func (m *sessionRelays) identityLocked(record *relayRecord, key relayIdentityKey) *relayIdentity {
	m.floorPassedLocked(record, key)
	if identity, ok := record.identities[key]; ok {
		return identity
	}
	if done := record.done[key.streamID]; done != nil && done.all.contains(key.seq) {
		return nil
	}
	if record.receipting[key] != nil {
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
	if identity.role != relayRoleInFlight {
		return
	}
	if record.receipting == nil {
		record.receipting = map[relayIdentityKey]*relayIdentity{}
	}
	record.receipting[identity.key] = identity
}

func (r *relayRecord) messageLocked(key relayIdentityKey) *relayIdentity {
	if r == nil {
		return nil
	}
	if identity := r.identities[key]; identity != nil {
		return identity
	}
	return r.receipting[key]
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
	key := relayIdentityKey{streamID: frame.streamID, seq: frame.streamSeq}
	identity := m.identityLocked(record, key)
	if identity == nil {
		frame.folded, frame.afterNak = true, record.unacked[key]
		if frame.afterNak {
			record.unacked[key] = false
		} else {
			frame.whole.again = true
		}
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
	if frame.gap && !frame.gapLeftOut && frame.gapReason == bus.RelayGapRetention && frame.relay.gapStream == frame.streamID {
		frame.relay.gaps = nil
	}
	proven := published.is(relayTokenProven)
	published.state &^= relayTokenProven
	m.publishedLocked(published)
	if !proven {
		m.sentLocked(published, frame.relay, frame.identity)
	}
}

func (m *sessionRelays) sentLocked(token *relayToken, record *relayRecord, identity *relayIdentity) {
	if record == nil || record.ended {
		return
	}
	if identity != nil {
		identity.sends++
		if identity.phase == relayPhaseUnsent {
			identity.phase = relayPhaseSent
		}
	}
	m.outcomes().sent(token.copied, token.again)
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

func owedNow(record *relayRecord, identity *relayIdentity, unseen map[*relayIdentity]bool) bool {
	return !record.replacedLocked(identity) && !identity.phase.completed() && (identity.entry != 0 || identity.sends > 0 && (!identity.phase.settled() || unseen[identity]))
}

func (m *sessionRelays) framePublishFailed(frame *relayFrame) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	proven := frame.whole.is(relayTokenPublished) || frame.notice != nil && frame.notice.is(relayTokenPublished)
	m.unsentLocked(frame.whole)
	if frame.afterNak && !proven {
		m.nextFollowsNakLocked(frame)
	}
}

func (m *sessionRelays) nextFollowsNakLocked(frame *relayFrame) {
	if frame.relay == nil {
		return
	}
	key := relayIdentityKey{streamID: frame.streamID, seq: frame.streamSeq}
	if _, dropped := frame.relay.unacked[key]; dropped {
		frame.relay.unacked[key] = true
		return
	}
	if identity := frame.identity; identity != nil && !identity.phase.acknowledged() {
		identity.nakPending = true
	}
}

func (m *sessionRelays) dropTokensLocked(token string, frame *relayFrame) {
	delete(m.frames, token)
	delete(m.noticeFrames, frame.noticeToken())
}

func (m *sessionRelays) settleLocked(record *relayRecord, identity *relayIdentity) {
	record.settledOn(identity.key.streamID).all.add(identity.key.seq)
	m.floorReadDueLocked(record)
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
	if record == nil || record.ended || streamID == record.floorStream && seq <= record.floor {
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

func keptOn(record *relayRecord, streamID string) int {
	kept := 0
	for key, identity := range record.identities {
		if identity.phase.settled() && key.streamID == streamID {
			kept++
		}
	}
	return kept
}

func (m *sessionRelays) floorReadDueLocked(record *relayRecord) {
	run, consumer := record.owner, record.consumer
	if m.doneRangesBound == 0 || consumer.streamID == "" || record.endFloorRead != nil || !record.pending.created.IsZero() {
		return
	}
	now := m.clk().Now()
	if !record.floorReadAt.IsZero() && now.Sub(record.floorReadAt) < m.floorReadInterval {
		return
	}
	ranges := 0
	if done := record.done[consumer.streamID]; done != nil {
		ranges = len(done.all)
	}
	if ranges+keptOn(record, consumer.streamID)+len(record.unacked) <= m.doneRangesBound {
		return
	}
	ctx, end := context.WithCancel(m.ctx)
	record.floorReadAt, record.endFloorRead = now, end
	m.runs.Go(func() {
		m.readFloor(ctx, run, consumer)
		m.framesMu.Lock()
		record.endFloorRead = nil
		m.framesMu.Unlock()
		end()
	})
}

func (m *sessionRelays) readFloor(ctx context.Context, run *relayRun, consumer relayConsumer) {
	callCtx, cancel := clock.WithShownTimeout(m.clk(), ctx, relayRestartCallBudget())
	info, err := m.delivery.consumers.InfoByName(callCtx, consumer.name)
	cancel()
	switch {
	case err == nil && info.Created.Equal(consumer.created):
		m.floorOffered(run, relayConsumerFloor{streamID: consumer.streamID, created: info.Created, delivered: info.Delivered.Stream,
			ackFloor: bus.AckFloor(bus.ConsumerPosition{
				AckFloorStream: info.AckFloor.Stream, AckFloorConsumer: info.AckFloor.Consumer,
				OptStartSeq: info.Config.OptStartSeq, DeliveredStream: info.Delivered.Stream,
				NumAckPending: info.NumAckPending,
			})})
	case err == nil, ctx.Err() != nil, errors.Is(err, bus.ErrSessionConsumerNotFound):
	default:
		m.logger.Warn("session relay could not read its consumer for a floor to prune its record to",
			slog.String("session_id", run.sessionID), slog.String("error", err.Error()))
	}
}

func (m *sessionRelays) heldLocked(record *relayRecord, identity *relayIdentity) bool {
	return record != nil && identity != nil && record.identities[identity.key] == identity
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
	m.gaps.topicGapLeaves(frame.run.sessionID, frame, false)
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
	if !token.sending.withheld {
		token.sending = frame.sendingNow()
	}
	token.sending.handedOut = true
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
	run.releaseEndedLocked()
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

func (r *relayRun) releaseEndedLocked() {
	if r.returned && r.relay != nil && r.relay.ended {
		r.relay = nil
	}
}

func (m *sessionRelays) finish(record *relayRecord, cause relayCancelReason) {
	runID := record.owner.id
	recreations := m.looks.relayEnds(record.sessionID, record.looks)
	for i, recreation := range recreations {
		recreations[i] = record.onItsStream(recreation)
	}
	open := m.finishLocked(record)
	m.framesMu.Unlock()
	m.log.consumersRecreated(recreations)
	m.outcomes().relayEnded(open)
	m.log.relayEnd(record.sessionID, record.id, runID, cause, open)
}

func (m *sessionRelays) finishLocked(record *relayRecord) int {
	record.ended = true
	if record.endFloorRead != nil {
		record.endFloorRead()
	}
	open := record.open
	m.openReceipts -= record.open
	for _, identity := range record.identities {
		if record.streamGoneLocked(identity.key.streamID) {
			m.dropAfterReceiptCheckLocked(record, identity)
			continue
		}
		if !identity.phase.settled() && len(identity.notices) > 0 {
			m.refusedLocked(identity, identity.notices[0].copied, refusalTooLarge)
		}
		m.dropForgottenLocked(identity)
	}
	for _, kept := range record.withheld {
		delete(m.withheldTokens, kept.subject)
	}
	delete(m.records, record)
	m.leaveAnswersLocked(record)
	record.identities, record.done, record.unacked, record.withheld, record.open = nil, nil, nil, nil, 0
	record.owner.releaseEndedLocked()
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
			if identity.receipt == relayReceiptNone && owedNow(record, identity, unseen) {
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
			if owedNow(record, identity, unseen) && (first.IsZero() || identity.storedAt.Before(first)) {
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
	if msg.Header == nil || !strings.HasPrefix(msg.Subject, bus.RelayReplyPrefix) {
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

func namesEarlierSending(answer *nats.Msg, last uint64) bool {
	named, err := strconv.ParseUint(answer.Header.Get(relayHeaderSending), 10, 64)
	return err == nil && named < last
}
