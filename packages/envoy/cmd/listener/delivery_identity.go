// The identity record of each session relay: what a listener's relay of a session framed to it
// and what the session answered, keyed by session, stream identity and stored sequence, never by
// the server's delivery count, for the relay's whole life (docs/architecture.md, "Relays, runs and
// passes", "Receipts and the boundary", "Open receipts"). It is what counts each receipt, each
// completion and each refusal of a stored message once in a relay, whatever copy of the message
// the session answers and whichever run or pass sent it, and what the relay finisher counts the
// open receipts of when the relay ends.
//
// A relay lasts from the run that takes the session until the session is no longer this
// listener's to relay. Its runs share its record: a run a new run replaces (a new delivery epoch,
// a resume of a run that ended or is returning on its own) leaves it to the run that replaced it,
// and a pass a pause, a pull's end, a reconnect or a retry ends leaves it to the run's next pass.
// Every field of a record and of its identities, and the relays' totals, are guarded by
// sessionRelays.framesMu, the lock a frame's publish and a reply's lookup already take, so a
// prompt reply finds the identity its frame recorded before the publish.

package main

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nuid"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
)

// relayForgottenTokensKept is how many reply tokens of a message's copies, and of the notices
// sent in their place, a forget dropped the record keeps, the newest: a reply to one of them
// counts in the record once and moves no acknowledgement (onReply). Each rewind or restart at the
// ack floor sends the session its unacknowledged messages again under new tokens, up to the
// consumer's MaxAckPending of them, so keeping every copy's token for the relay's life would grow
// without bound across a stalled session's rewinds; a session that wakes answers the copies it
// read, the newest among them, and one answer is all a receipt needs. No identity is dropped for
// this: only the tokens of its older copies and notices.
const relayForgottenTokensKept = 4

// relayDoneRangesBound is how many done ranges of one stream a relay's record holds before the
// relay reads its own consumer for a floor to prune them to (floorReadDueLocked): 256, 4 KiB at 16
// bytes a range. A session that completes its messages in order holds a range for each run of them
// that no other subject's message interrupts (seqRanges), so only one whose messages fall between
// other subjects' adds a range at each completion, and a relay start or a full registration prunes
// those too. The bound keeps such a record a few KiB, and the prune drops every range at or below
// the consumer's ack floor, so a session that completes in order passes the bound again only after
// about as many completions more. It does not hold for a session that leaves an early frame
// unanswered and completes later ones: the unanswered message pins the ack floor below it, and the
// prune keeps every range above the ack floor, since the consumer can still deliver those messages
// again, so the session's ranges pass the bound until it completes that message, or until the
// stream's age limit removes the message and the server moves the floor past it, which the limit
// does under interest retention as under limits retention. The relay's end drops them all.
const relayDoneRangesBound = 256

// relayFloorReadInterval is the least time, on the relays' clock, from one start of a relay's read
// of its own consumer to its next (floorReadDueLocked): 90 s, a session's heartbeat
// (contracts.SessionHeartbeat). A relay past its bound reads its consumer no more often than a full
// registration at each of its session's heartbeats would, and a relay within it reads none, so the
// reads grow with the relays whose sessions complete that much, not with the sessions. Between two
// reads a record grows by what its session completes in one interval.
const relayFloorReadInterval = contracts.SessionHeartbeat

// relayRecord is the identity record of one relay of a session.
type relayRecord struct {
	// id is the relay's id, new at each relay start.
	id        string
	sessionID string
	// owner is the run that holds the relay now: its first run, then each run that replaced one.
	owner *relayRun
	// ending is set when apply or stopAll took the session from a live owner for a cause that ends
	// the relay, endCause, which the owner's exit finishes (runExited); ended once the finisher
	// ended it.
	ending, ended bool
	endCause      relayCancelReason
	// cause is what made the relay, which its relay_start record names (relayStartCause).
	cause relayStartCause
	// started is set at the relay's first successful consumer start. positions keeps each
	// stream's boundary H and largest prior delivered position separately: a recreated stream
	// can reuse sequences while forgotten tokens of the old stream still await receipts.
	started   bool
	positions map[string]relayPositions
	// gain is the evidence of the bind whose gain started the relay (relayRun.gain), nil for a
	// relay no gain started; move is the move judgment of the relay's first successful consumer
	// start (judgeMove), which no later start of any of its runs makes again.
	gain *bindEvidence
	move relayMoveJudgment
	// identities is every stored message the relay framed, or refused, and has not settled: no
	// completion seen, and no refusal acknowledged. Settled ones are kept as done, sorted ranges of
	// sequences by stream identity.
	identities map[relayIdentityKey]*relayIdentity
	done       map[string]*seqRanges
	// generation is when the server created the consumer the relay's latest successful start left
	// standing (bus.SessionConsumerStart.CreatedAt), zero before the first. pending is a floor of
	// that consumer, read since that start by a registration or by the relay itself (floorOffered),
	// which the record prunes its done ranges to once a frame shows the consumer delivered past it
	// (floorPassedLocked); zero for none.
	generation time.Time
	pending    relayConsumerFloor
	// floorReadAt is when, on the relays' clock, the relay last started a read of its own consumer
	// (floorReadDueLocked), zero before the first; endFloorRead ends the read in flight, nil while
	// none is.
	floorReadAt  time.Time
	endFloorRead context.CancelFunc
	// open is the receipts the relay took and saw no completion for; awaiting is its framed
	// messages with no receipt yet.
	open, awaiting int
}

// relayPositions is one stream's boundary H, raised only by a recreation, and the largest
// delivered position read before keeping or recreating its consumer.
type relayPositions struct {
	boundary, priorDelivered uint64
}

// relayReceipt is all a reply's token needs to count the reply: a live frame's (onReply), or a
// forgotten token's, which retains neither the frame's payload-bearing acker nor its run; release
// still owns the complete forgotten frames. delivered is the delivery count of the copy the token
// was sent on, which the reply's lines name, whatever copy of the message the relay framed since.
// notice marks the token of a frame's too-large notice (relayFrame.noticeReply), whose answers
// count no receipt or completion: the notice's publish counted the message's refusal, and a nak
// of it counts as a nak (onReply).
type relayReceipt struct {
	sessionID string
	relay     *relayRecord
	identity  *relayIdentity
	delivered uint64
	notice    bool
}

// relayConsumerFloor is what a registration's consumer call read of a session consumer it found
// standing and left standing (bus.SessionConsumers.Ensure), or the relay's own read of its consumer
// (sessionRelays.readFloor), which the session's relay may prune its record's done ranges to in the
// middle of a pass (sessionRelays.floorOffered): the stream's identity the registration read, or
// the one whose done ranges the relay's read is for, when the server created the consumer, the
// stream sequence the consumer had every message acknowledged through (ackFloor) and the last it
// had delivered (delivered). The zero value is no floor, which a registration whose call created
// the consumer and an edge role claim hand on; a call that failed hands on nothing.
type relayConsumerFloor struct {
	streamID            string
	created             time.Time
	ackFloor, delivered uint64
}

// relayIdentityKey names a stored message within one relay's record: the stream's identity and
// the message's stream sequence.
type relayIdentityKey struct {
	streamID string
	seq      uint64
}

// relayIdentity is what a relay knows of one stored message it framed and has not settled.
type relayIdentity struct {
	key relayIdentityKey
	// storedAt is when the stream stored the message.
	storedAt time.Time
	// subject and role are what its outcomes' lines name (countedDelivery): the message's subject
	// and the role whose message it is, empty for a session's own. Each line names the delivery
	// count of the copy it is about: a frame's, a reply's copy (relayReceipt), or a refusal's.
	subject string
	role    string
	// sends counts the copies the relay published.
	sends int
	// received is set at the relay's first receipt of the message, which opens it until its
	// completion (open); awaiting is set while a copy went out and no receipt came yet.
	received, open, awaiting bool
	// nakPending is set by the session's nak of a copy and cleared by the next copy, which counts
	// in that nak and not as a redelivery.
	nakPending bool
	// refused is set at the relay's first refusal of the message.
	refused bool
	// settled is set once the record let the message go: its completion, or a refusal the relay
	// acknowledged.
	settled bool
	// forgotten is the reply tokens of its copies, and of the notices sent in their place, a forget
	// dropped, oldest first, at most relayForgottenTokensKept (sessionRelays.forgotten).
	forgotten []string
}

// seqRanges is a sorted list of disjoint, non-adjacent ranges of stream sequences. Two sequences
// join one range only where they are adjacent in the stream, so a relay whose session completes
// its messages in order still holds a range for each run of them that no other session's message
// interrupts: a session whose messages fall between another's holds one range per completion until
// a prune at the consumer's ack floor drops them (relayStarted, floorPassedLocked), whose floor the
// relay reads itself once they pass relayDoneRangesBound (floorReadDueLocked).
type seqRanges []seqRange

type seqRange struct{ first, last uint64 }

// at is the index of the first range whose last sequence is at or above seq.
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

// add adds seq, merging it with the ranges beside it.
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

// dropThrough drops every sequence at or below floor.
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

// relayEndedBy reports whether a run's end for cause ends its relay: the session is no longer this
// listener's to relay. A run a new epoch replaced, and one that returned on its own with no such
// cause (relayCancelUnknown), end no relay.
func relayEndedBy(cause relayCancelReason) bool {
	switch cause {
	case relayCancelNotOurs, relayCancelSessionGone, relayCancelListenerStopping, relayCancelBindingLost:
		return true
	}
	return false
}

// relayFor makes run the owner of sessionID's relay: the relay of previous, the run it replaces,
// unless the finisher ended that relay or is about to, or previous's end was decided for a cause
// that ends it (relayRun.decideEnd, relayEndedBy), and a new relay with a new id and record, made
// for cause, otherwise. A relay whose end previous's own lookup, or a stop that read the
// listener's stop, decided is that run's to finish at its exit (runExited), for that cause, even
// where a registration of a new epoch is heard before that exit. It reports whether run joined a
// relay that had started, so that it replaced a run of that relay (run_replaced); a run that joins
// a relay no start of which succeeded replaces none that relayed anything, and writes no record.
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

// relayStarted takes a successful consumer start of run into its relay's record: the boundary H
// and the largest prior delivered position, and the done ranges the consumer can no longer hand
// back go: those at or below the floor the start read, and those of another stream. A message the
// record has not settled stays whatever its sequence. The record takes the consumer the start left
// standing as its generation, and drops the floor a registration offered before the start
// (floorOffered): the start pruned to a floor of its own, and a floor read of a consumer the start
// replaced says nothing of the one standing now. The relay's first start judges its move
// (judgeMove), from the session's machine mark, which it takes, the evidence of the bind whose
// gain started the relay, and the consumer as the start read it before it kept or recreated it,
// and counts the move it judged.
//
// Once framesMu is let go, the relay's first start writes its relay_start record, which it
// captured with the judgment, and a start that recreated the consumer its consumer_recreated
// record. A start a gain made reaches relay-start-after-judgment-before-record between the two
// (startRecordHold), on the relays' own context, never the run's, so a record a test holds there
// is written whole after a later bind, and after its run was cancelled, with the bind and the
// judgment it committed.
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

// startRecordHold is relay-start-after-judgment-before-record for r, a relay start a gain made
// whose judgment is committed and record captured: the observation build holds it there, by the
// session, the relay and run, the bind's id and its acquisition's ordinal, on the relays' own
// context (the listener's stop), and a package test through beforeStartRecord. Every other build
// passes at once. No mutex is held, so other relays, later binds and the loop go on.
func (m *sessionRelays) startRecordHold(r relayStartRecord) {
	point := observationPoint{SessionID: r.sessionID, RelayID: r.relayID, RunID: r.runID, BindID: r.move.bind.bindID, Acquisition: r.move.bind.acquisition}
	observeRelayStartBeforeRecord(m.ctx, point)
	if m.beforeStartRecord != nil {
		m.beforeStartRecord(point)
	}
}

// floorOffered takes floor, which a full registration of run's session or the relay's own
// consumer read made (relayConsumerFloor), as the pending floor of run's relay, where it is a
// floor of the consumer the relay's latest start left standing: one the server created at the
// instant that start reported (relayRecord.generation). It drops a floor of no consumer, one of
// another consumer of the same name, which frames of the consumer the start left standing can
// still be queued behind, and any floor of a relay no start of which succeeded.
//
// A floor of the same stream as the one pending is dropped too, and the pending one kept until a
// frame crosses it: the first message the consumer delivered after that read crosses it, while
// each later read names a delivered position the pass may not have reached yet. Taking every
// offered floor in place of the one pending would move the crossing ahead of a pass that lags its
// consumer by the deliveries between two offers at each offer, and no floor would ever be applied.
// The floor kept is no less true for being older, since the consumer delivers nothing at or below
// its ack floor again. A newer one comes from a full registration after it is applied, or from the
// relay's own read of its consumer once the record's done ranges pass their bound; a heartbeat on
// the unchanged path reads no consumer and offers none. A floor of another stream replaces the one
// pending, which no frame of the pass's stream would cross.
// Nothing is pruned here: the record prunes to the floor once a frame shows the consumer delivered
// past it (floorPassedLocked). A start after it drops it (relayStarted).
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

// floorPassedLocked prunes record to its pending floor once key, a message of that floor's stream
// the relay's pass took, lies above both the floor's ack floor and the last sequence the consumer
// had delivered when the read that offered the floor read it: the done ranges of that stream at or
// below the ack floor go, and so does the pending floor. The consumer hands on no message at or
// below its ack floor again, and every copy of one that it delivered before that read reaches the
// pass ahead of key, since the server delivers in order and the pull hands on what it received in
// order (bus.SessionPull): so each such copy was judged against those ranges before they went. A
// completion above the ack floor stays done, since the consumer can still deliver it again, and
// no unsettled message leaves the record, whatever its sequence: the presence observer settles one
// the stream removed.
func (record *relayRecord) floorPassedLocked(key relayIdentityKey) {
	floor := record.pending
	if floor.created.IsZero() || key.streamID != floor.streamID || key.seq <= max(floor.delivered, floor.ackFloor) {
		return
	}
	if done := record.done[key.streamID]; done != nil {
		done.dropThrough(floor.ackFloor)
	}
	record.pending = relayConsumerFloor{}
}

// identityLocked is the record's identity of key, made when the record holds none, and nil when
// the record settled the message already. A message past the record's pending floor prunes the
// record to that floor first (floorPassedLocked).
func (record *relayRecord) identityLocked(key relayIdentityKey) *relayIdentity {
	record.floorPassedLocked(key)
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

// frameRecordedLocked records frame, about to be published for msg, in its relay's record before
// the publish, so a prompt reply finds it, and decides whether the copy is sent again: the relay
// sent the message before, its delivery count is above 1, or its sequence is at or below the
// largest prior delivered position of the relay's starts. The copy after the session's own nak
// counts in that nak instead.
func (m *sessionRelays) frameRecordedLocked(frame *relayFrame, msg bus.SessionMessage) {
	record := frame.relay
	if record == nil || record.ended {
		return
	}
	identity := record.identityLocked(relayIdentityKey{streamID: frame.streamID, seq: frame.streamSeq})
	if identity == nil {
		// A copy of a message the relay settled: sent before.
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

// framePublished counts frame, which its publish sent: one copy, and a redelivery where it is
// one. The message waits for its receipt from its first copy on, unless a reply came already.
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
	m.outcomes().sent(countedDelivery{streamSeq: frame.streamSeq, subject: frame.subject, role: frame.role,
		session: record.sessionID, deliveryCount: frame.delivered}, frame.again)
}

// framePublishFailed hands back the nak a copy that did not go out took (frameRecordedLocked), so
// the copy sent in its place counts in it.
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

// receiptLocked counts identity's first receipt in record, from a reply to the copy whose delivery
// count is delivered: as a receipt after a hand-over at or below the relay's boundary, as received
// above it. The receipt is open until its completion.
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

// delivery is identity as its outcomes' lines name it, a message of record's session, at the copy
// whose delivery count is delivered.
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

// settleLocked lets identity go: it leaves the record (retireLocked), and its sequence joins the
// record's done ranges, so a later copy of it counts no receipt again. An open receipt a
// listener's own answer settled stays open: no completion of the session's closed it. Ranges past
// their bound start the relay's read of its consumer (floorReadDueLocked).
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

// floorReadDueLocked starts the relay's own read of its consumer (readFloor) once record holds
// more than doneRangesBound done ranges of streamID (ranges), unless a read of the relay's is in
// flight, one started less than floorReadInterval ago on the relays' clock, or a floor of
// streamID is pending already, which floorOffered would keep in place of the read's. The read
// runs on a goroutine of its own, off framesMu, which the caller holds, so neither the reply
// callback nor a registration waits for it, and it ends with the relay (finishLocked) or the
// listener's stop.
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

// readFloor reads run's consumer within ctx and relayRestartCallBudget on the relays' clock, for
// the done ranges of streamID (floorReadDueLocked), and offers the floor it read, by the rule a
// registration's consumer call reads one by (bus.AckFloor), as the relay's pending floor
// (floorOffered). It offers only a floor of generation, the consumer the relay's latest start
// left standing when the read began, which stands on the stream of those ranges: a start on a
// stream made again while the read waits leaves a consumer of another stream that floorOffered's
// own check, made when the read lands, would take under streamID's name. A read that fails offers
// nothing, and is logged unless ctx ended, which the relay's end and the listener's stop do, or
// the read found no consumer, which the relay's next restart finds too.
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

// retireLocked takes identity out of record: it is settled, leaves the messages awaiting a
// receipt, and the tokens of its forgotten copies go with it. An open receipt stays open, as
// settleLocked keeps it.
func (m *sessionRelays) retireLocked(record *relayRecord, identity *relayIdentity) {
	identity.settled = true
	m.stopAwaitingLocked(record, identity)
	for _, token := range identity.forgotten {
		delete(m.forgotten, token)
	}
	identity.forgotten = nil
	delete(record.identities, identity.key)
}

// replyCountedLocked counts reply, heard on receipt's token, in the message's relay record, each
// line at the delivery count of the copy that token was sent on. A received, or a done with no
// received before it, is the message's receipt, and a done its completion; a nak is the session's
// nak, of the message the receipt's identity names even where the record settled it, and of one
// message of the session where the reply's copy carried no identity. A reply the socket bridge
// wrote itself for a frame the edge withholds, and a session's answer other than a nak to a
// too-large notice (withheld, its reason beside it; onReply), is a refusal and none of those; its
// done lets the message go.
func (m *sessionRelays) replyCountedLocked(receipt relayReceipt, reply string, withheld bool, reason string) {
	record, identity, delivered := receipt.relay, receipt.identity, receipt.delivered
	if record == nil || record.ended {
		return
	}
	naked := identity
	if identity != nil && identity.settled {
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
		if naked != nil {
			m.outcomes().nak(naked.delivery(record, delivered))
		} else {
			m.outcomes().nakOf(record.sessionID)
		}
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

// refusedLocked counts identity's first refusal in record, under reason, of the copy whose delivery
// count is delivered.
func (m *sessionRelays) refusedLocked(record *relayRecord, identity *relayIdentity, reason string, delivered uint64) {
	if identity.refused {
		return
	}
	identity.refused = true
	m.outcomes().refused(identity.delivery(record, delivered), reason)
}

// refuse counts the relay's refusal of msg, a message of the stream streamID that run did not
// frame or whose frame NATS refused: once for the message in the relay, under reason. role is the
// role whose message msg is, which the record takes where msg has no identity yet (a frame takes
// its own, frameRecordedLocked). acked says the relay acknowledged it, which lets the message go;
// one whose acknowledgement failed comes again, and its refusal counts nothing more.
func (m *sessionRelays) refuse(run *relayRun, streamID string, msg bus.SessionMessage, role, reason string, acked bool) {
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	record := run.relay
	if record == nil || record.ended {
		return
	}
	identity := record.identityLocked(relayIdentityKey{streamID: streamID, seq: msg.StreamSeq})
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
	}
}

// forgottenLocked keeps token, the reply token of frame, which a forget dropped, and the token of
// the frame's too-large notice where one went out, so a reply to either still counts once in its
// relay's record: for a message the record has not settled, and only the newest
// relayForgottenTokensKept of its tokens.
func (m *sessionRelays) forgottenLocked(token string, frame *relayFrame) {
	identity := frame.identity
	if frame.relay == nil || frame.relay.ended || identity == nil || identity.settled {
		return
	}
	if m.forgotten == nil {
		m.forgotten = map[string]relayReceipt{}
	}
	m.forgotten[token] = relayReceipt{sessionID: frame.run.sessionID, relay: frame.relay, identity: identity, delivered: frame.delivered}
	identity.forgotten = append(identity.forgotten, token)
	if notice := frame.noticeToken(); notice != "" {
		m.forgotten[notice] = relayReceipt{sessionID: frame.run.sessionID, relay: frame.relay, identity: identity, delivered: frame.delivered, notice: true}
		identity.forgotten = append(identity.forgotten, notice)
	}
	if drop := len(identity.forgotten) - relayForgottenTokensKept; drop > 0 {
		for _, old := range identity.forgotten[:drop] {
			delete(m.forgotten, old)
		}
		identity.forgotten = slices.Delete(identity.forgotten, 0, drop)
	}
}

// endRelayOf is the relay finisher's call from apply and stopAll, which have just cancelled run,
// the session's current run, for cause, a cause that ends its relay: a relay whose run has
// returned is finished at once, and one whose run is live is marked ending, for cause, and
// finished at that run's exit (runExited), once the run has stopped taking receipts.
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

// runExited is the relay finisher's call from run's exit: run has returned for cause, the cause
// that decided its end (relayRun.endedFor), or else the one its context carries. It finishes
// run's relay when run still holds it and the relay was marked ending, for the cause it was marked
// for, or cause ends it; a run a new run replaced leaves the relay to that run, and a relay
// already finished counts nothing more.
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

// finish ends record for cause, once, under framesMu, which it lets go: it counts the open
// receipts the end answers, and writes the relay's relay_end record where a start of the relay
// succeeded, so a relay whose run was cancelled before any start writes no end of a relay that
// never started.
func (m *sessionRelays) finish(record *relayRecord, cause relayCancelReason) {
	started, runID := record.started, record.owner.id
	open := m.finishLocked(record)
	m.framesMu.Unlock()
	m.outcomes().relayEnded(open)
	if started {
		m.log.relayEnd(record.sessionID, record.id, runID, cause, open)
	}
}

// finishLocked ends record, once: it answers the open receipts its end counts, takes them and its
// messages awaiting a receipt off the relays' totals, ends its read of its consumer in flight, and
// drops the record.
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
	delete(m.records, record)
	record.identities, record.done, record.open, record.awaiting = nil, nil, 0, 0
	return open
}

// openReceiptsNow is the receipts the relays hold open now, 0 for no relay.
func (m *sessionRelays) openReceiptsNow() int {
	if m == nil {
		return 0
	}
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	return m.openReceipts
}

// awaitingReceiptsNow is the distinct messages the relays framed with no receipt yet, 0 for no
// relay.
func (m *sessionRelays) awaitingReceiptsNow() int {
	if m == nil {
		return 0
	}
	m.framesMu.Lock()
	defer m.framesMu.Unlock()
	return m.awaitingReceipts
}

// owedOldestSeconds is the age, on the relay's clock, of the oldest stored message a relay framed
// and saw no completion for, among the sessions in state (recipientLive or recipientUnresponsive),
// and 0 when none is owed or for any other state. The oldest of each relay is read under framesMu,
// and each session's state after it, from the session cache (session.SessionRegistry.Lookup).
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

// recipientStateOf is the recipient state sessionID is owed messages in: live while its last
// registration is within the live window, unresponsive otherwise.
func recipientStateOf(sessions *session.SessionRegistry, sessionID string) string {
	if sessions != nil {
		if _, state := sessions.Lookup(sessionID); state == session.Live {
			return recipientLive
		}
	}
	return recipientUnresponsive
}

// relayAnswerOf reads the mark of a reply the socket bridge wrote itself (relaySocket.withhold):
// whether msg carries it, and the reason the bridge withheld the frame for.
func relayAnswerOf(msg *nats.Msg) (withheld bool, reason string) {
	if msg.Header == nil || msg.Header.Get(relayHeaderAnswer) != relayAnswerWithheld {
		return false, ""
	}
	return true, msg.Header.Get(relayHeaderAnswerReason)
}
