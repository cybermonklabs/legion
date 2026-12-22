// The moves of the session relays (docs/architecture.md, "Moves"): envoy_session_relay_moves_total
// counts each relay start that takes a session over from another listener, once, by kind. A relay
// judges its move once, at its first successful consumer start, and keeps the judgment, its inputs
// and its result, unchanged for its life (relayMoveJudgment). The judgment reads two things: the
// session's machine mark, which a registration or a change of the session cache sets where the
// session's previous entry named consumer delivery on another machine id, and which counts only
// for a start under the bind epoch it was stamped with (relayMoveMarks); and the evidence of the
// bind whose gain started the relay (bindEvidence), which each successful bind publishes into the
// listener's holder (bindEvidenceHolder) before it calls setOwned(true), and which the relay loop
// copies into each relay that gain starts. No move writes a line of its own; under ENVOY_RELAY_LOG
// the relay log records carry each bind's evidence and each start's judgment (relay_log.go).

package main

import (
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nuid"
	"github.com/sjawhar/envoy/internal/bus"
)

// relayMovesMetric is the series of the relays' moves, by kind.
const relayMovesMetric = "envoy_session_relay_moves_total"

// The kinds envoy_session_relay_moves_total counts a move by, each written at 0 from the start.
const (
	// moveMachine: the session's previous relay ran on another machine. The registration that
	// started this relay, or the change of the session cache that did, found the session's previous
	// entry naming consumer delivery on another machine id (relayMoveMarks).
	moveMachine = "machine"
	// moveBinding: the session's previous relay ran in another process of this machine, whose
	// binding this process took, an estimate the bind's evidence judges (bindEvidence.countsMove).
	moveBinding = "binding"
)

// relayMoveKinds is the fixed list of envoy_session_relay_moves_total's kind label.
var relayMoveKinds = []string{moveMachine, moveBinding}

// relayMoveMarks is, by session, the machine mark of the latest registration or cache change whose
// previous entry named consumer delivery on another machine id. A mark is pending from its making
// until the entry write that moves the session here has taken effect, and is then stamped with the
// relay set's bind epoch at that moment (sessionRelays.bindEpoch), whether or not this process
// holds the binding then. Each actual acquisition read that finds another process holding the
// binding advances the epoch (bindEvidenceHolder.holderEpoch). A mark is kept until a relay start
// takes it under a bind none of whose reads found another holder after the mark was made.
//
// A registration sets a pending mark before its entry write (registrationMove.marked), since that
// write can start the session's relay through the cache's watch before the registration tells the
// relay (sessionRelays.onChange), and stamps it once the write has taken effect
// (registrationMove.recorded), where it is still its own. This process's session cache sets a
// stamped mark when it applies a change whose previous entry names consumer delivery on another
// machine id and whose new entry names this one (cacheChanged): the change has taken effect, and
// the process that relays the session judges its move whichever process served the registration.
// A later mark of the session replaces the earlier, so one hand-over counts once.
//
// The relay's first successful consumer start takes the session's mark (take): a pending one, or one
// stamped with the current epoch, counts the move (judgeMove), and any other is dropped. A mark
// stamped under an earlier epoch is no move of the relay starting now: a read since found another
// process holding the binding, which may have relayed the session between. No pass
// that finds the session not this process's to relay retires a mark, since its entry write can
// still be in flight. A registration answered anything but 200 clears its own mark where no relay
// took it and no later mark replaced it (registrationMove.refused), and a session whose record
// leaves the cache drops a stamped mark, keeping a pending one, whose write is still in flight
// (departed). A nil relayMoveMarks keeps no mark: a delivery with no relay.
type relayMoveMarks struct {
	// epoch reads the bind epoch of the relay set that keeps these marks (sessionRelays.bindEpoch);
	// startSessionRelays sets it before any registration, and nil reads 0.
	epoch func() uint64
	mu    sync.Mutex
	last  uint64
	marks map[string]relayMoveMark
}

// relayMoveMark is one session's machine mark: its number, which only a later mark of the session
// replaces, and, once stamped, the bind epoch it was stamped with.
type relayMoveMark struct {
	number  uint64
	stamped bool
	epoch   uint64
}

// bindEpoch is the current bind epoch, 0 for marks of no relay set.
func (m *relayMoveMarks) bindEpoch() uint64 {
	if m.epoch == nil {
		return 0
	}
	return m.epoch()
}

// putLocked makes mark sessionID's, replacing any earlier one, under a new number, which it returns.
func (m *relayMoveMarks) putLocked(sessionID string, mark relayMoveMark) uint64 {
	if m.marks == nil {
		m.marks = map[string]relayMoveMark{}
	}
	m.last++
	mark.number = m.last
	m.marks[sessionID] = mark
	return m.last
}

// set marks sessionID as moved here from another machine, pending its entry write, and returns the
// mark, which only a later mark of the session replaces.
func (m *relayMoveMarks) set(sessionID string) uint64 {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.putLocked(sessionID, relayMoveMark{})
}

// stamp stamps sessionID's pending mark with the current bind epoch where it is still mark: its
// registration's entry write has taken effect, and no later mark replaced it.
func (m *relayMoveMarks) stamp(sessionID string, mark uint64) {
	if m == nil {
		return
	}
	epoch := m.bindEpoch()
	m.mu.Lock()
	defer m.mu.Unlock()
	if current, ok := m.marks[sessionID]; ok && current.number == mark && !current.stamped {
		m.marks[sessionID] = relayMoveMark{number: mark, stamped: true, epoch: epoch}
	}
}

// cacheChanged marks sessionID as moved here from another machine by a change of the session cache
// that has taken effect: a mark stamped at once with the current bind epoch, which replaces any
// earlier one.
func (m *relayMoveMarks) cacheChanged(sessionID string) {
	if m == nil {
		return
	}
	epoch := m.bindEpoch()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.putLocked(sessionID, relayMoveMark{stamped: true, epoch: epoch})
}

// clear drops sessionID's mark where it is still mark: no relay took it, and no later mark replaced
// it.
func (m *relayMoveMarks) clear(sessionID string, mark uint64) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.marks[sessionID].number == mark {
		delete(m.marks, sessionID)
	}
}

// take drops sessionID's mark, whatever it is, and reports whether it counts for a relay start
// under epoch, the current bind epoch: a pending mark, whose write is still in flight, or one
// stamped with epoch.
func (m *relayMoveMarks) take(sessionID string, epoch uint64) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	mark, marked := m.marks[sessionID]
	delete(m.marks, sessionID)
	return marked && (!mark.stamped || mark.epoch == epoch)
}

// departed is sessionID's record leaving this process's session cache: a stamped mark goes, and a
// pending one stays, since its registration's entry write is still in flight.
func (m *relayMoveMarks) departed(sessionID string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.marks[sessionID].stamped {
		delete(m.marks, sessionID)
	}
}

// registrationMove is one registration's part in its session's machine mark (relayMoveMarks): the
// mark its pass set before the entry write, which the pass stamps once that write has taken effect,
// which a 200 leaves for the relay's first start to take, and which any other answer clears where
// no relay took it and no later mark replaced it. subscribeHandler makes one for each registration
// and settles it once, as it settles the registration's gap mark (registrationGap):
// answerRegistration where it writes the full path's 200, subscribeHandler itself where it writes
// the unchanged path's 200, and the handler's deferred settle on every other answer. From its
// making to its settle the registration is under way for the relay's start causes
// (relayRegistrations).
type registrationMove struct {
	marks         *relayMoveMarks
	registrations *relayRegistrations
	sessionID     string
	mark          uint64
	settled       bool
}

// registrationMove is the part of sessionID's registration in the session's machine mark, on the
// marks of m's relay (sessionDelivery.moves), and the registration under way on its registrations
// (sessionDelivery.registrationsUnderWay); a delivery with no relay keeps none.
func (m *sessionDelivery) registrationMove(sessionID string) *registrationMove {
	r := &registrationMove{sessionID: sessionID}
	if m != nil {
		r.marks, r.registrations = m.moves, m.registrationsUnderWay
	}
	r.registrations.begin(sessionID)
	return r
}

// marked is a pass of the registration whose previous entry named consumer delivery on another
// machine id, before its entry write: a pending mark.
func (r *registrationMove) marked() {
	if r != nil {
		r.mark = r.marks.set(r.sessionID)
	}
}

// recorded is a pass's entry write, which has taken effect (session.SessionRegistry.PutWithin
// returned): the mark the registration set is stamped with the bind epoch, where it is still its
// own.
func (r *registrationMove) recorded() {
	if r != nil && r.mark != 0 {
		r.marks.stamp(r.sessionID, r.mark)
	}
}

// answeredOK is the registration's 200, about to be written: its mark stays for the relay's first
// start.
func (r *registrationMove) answeredOK() {
	if r == nil || r.settled {
		return
	}
	r.settled = true
	r.registrations.end(r.sessionID)
}

// refused settles a registration that answered anything but 200: its mark clears, unless a relay
// took it already, whose start did take the session over, or a later mark replaced it.
func (r *registrationMove) refused() {
	if r == nil || r.settled {
		return
	}
	r.settled = true
	r.registrations.end(r.sessionID)
	if r.mark != 0 {
		r.marks.clear(r.sessionID, r.mark)
	}
}

// The sources of a bind read's time (bindRead.source): the "ts" of the durable's own info answer
// (bus.Client.ConsumerInfoWithTime), and, after a not-found answer, which carries none, the "ts" of
// the stream info answer read after it (bus.Client.StreamInfoTime).
const (
	bindReadConsumerInfo = "consumer_info"
	bindReadStreamInfo   = "stream_info"
)

// bindRead is a read of the machine's durable that an attempt of one acquisition of its binding
// made. It names no process: the answer names none, and the processes that bind one durable share
// its deliver subject.
type bindRead struct {
	// found is set where the durable's info answered; a not-found answer leaves it and the three
	// fields after it unset. pushBound, deliverSubject and created are the durable's subscription
	// evidence as the answer reads them: push-bound, its deliver subject, and the server's time
	// of its creation.
	found          bool
	pushBound      bool
	deliverSubject string
	created        time.Time
	// readAt is the time the server wrote on the answer, and source where that time comes from
	// (bindReadConsumerInfo, bindReadStreamInfo).
	readAt time.Time
	source string
}

// heldElsewhere reports whether info, a read of the machine's durable, finds another process
// holding the binding: push-bound, with a deliver subject other than own, the subject of this
// process's subscription (bus.Client.SubSubject, "" before it holds one). An "already bound"
// refusal of a bind alone is no such evidence, since this process's own earlier attempt can cause
// it.
func heldElsewhere(info *nats.ConsumerInfo, own string) bool {
	return info != nil && info.PushBound && info.Config.DeliverSubject != own
}

// bindEvidence is what one successful bind of the machine's binding read, published before that
// bind's setOwned(true) and never changed after: the relay loop copies it into each relay of the
// gain it starts (sessionRelays.gain), and each of those relays judges its binding move by it, and
// names its bind id in its relay_start record (relay_log.go).
type bindEvidence struct {
	// bindID is the bind's id, new at each successful bind, and acquisition the ordinal of the
	// acquisition it ended, from 1 for the process's first.
	bindID      string
	acquisition uint64
	// heldBefore is set where this process held the binding before this bind: a rebind of the same
	// process.
	heldBefore bool
	// holder is the first read of the bind's acquisition that found another process holding the
	// binding, nil where none did.
	holder *bindRead
	// read is the read that judged the bind: holder where there is one, and otherwise the latest
	// read of the acquisition; nil where no read of it was answered.
	read *bindRead
	// deliverSubject is the subject of this process's own subscription the bind made
	// (bus.Client.SubSubject).
	deliverSubject string
	// processStart is the server's time at this process's start (bindEvidenceHolder.started).
	processStart time.Time
}

// The branches of a bind's binding move judgment (bindEvidence.branch).
const (
	bindBranchSame   = "same"
	bindBranchHolder = "holder"
	bindBranchNone   = "none"
)

// branch is the branch the binding move judgment of e takes, the one countsMove follows: holder
// where the bind read another holder, whatever this process held before, otherwise same for a
// process that held the binding before, and otherwise none.
func (e *bindEvidence) branch() string {
	switch {
	case e.holder != nil:
		return bindBranchHolder
	case e.heldBefore:
		return bindBranchSame
	}
	return bindBranchNone
}

// countsMove reports whether a relay of the gain e started takes its session over from another
// process of this machine, by the session's consumer as the relay's first start read it before it
// kept or recreated it: created, the server's time of its creation, and delivered, how many
// deliveries it made, both zero where the start found no consumer. A bind whose read found another
// process holding the binding counts every relay of its gain, whatever this process held before,
// a session registered through this process before the bind among them, since the holder relays a
// registration made through any process of its machine. A rebind of the same process whose reads
// found no other holder counts none. A first bind that found no holder counts a relay whose
// consumer was created before this process started, by the server's clock, or has delivered a
// message. No local time stands in for the server's. A nil e, a relay no gain started or a gain no
// bind evidence came with, counts none.
func (e *bindEvidence) countsMove(created time.Time, delivered uint64) bool {
	switch {
	case e == nil:
		return false
	case e.holder != nil:
		return true
	case e.heldBefore:
		return false
	}
	return delivered > 0 || (!created.IsZero() && created.Before(e.processStart))
}

// bindEvidenceHolder is the listener's holder of its binds' evidence, which the start's bind and
// the self-health monitor's rebinds share (bindListenerDurable, rebuildListenerDependencies): the
// acquisition under way, whose first read that found another holder stands through every polling
// attempt of it, and the evidence of the latest successful bind, which the relay loop reads at a
// gain (sessionRelays.loop) and copies into the gain's relays. Each successful bind writes its
// bind record (relayLog.bind) through log, nil for none. A nil holder keeps nothing: a bind a
// test makes with no evidence.
type bindEvidenceHolder struct {
	log *relayLog
	mu  sync.Mutex
	// epoch advances on each acquisition read that finds another holder, under mu. Machine marks
	// and answered-gap marks snapshot it when made: a later bind alone changes nothing, so an
	// earlier holder read cannot invalidate a mark made after it (holderEpoch).
	epoch uint64
	// processStart is the server's time at the process's start (started).
	processStart time.Time
	// acquiring is the acquisition under way, nil until the first attempt after a successful bind;
	// acquisitions counts the acquisitions begun.
	acquiring    *bindAcquisition
	acquisitions uint64
	// bound is set once a bind of this process succeeded.
	bound bool
	// latest is the evidence of the latest successful bind, nil before the first.
	latest *bindEvidence
	// metric is freshness metadata only; immutable bind evidence above never changes.
	metric bindingMetricEvidence
}

// started records at, the time the server wrote on the stream info answer the listener read after
// it connected and before /v1 opened: the process's start, by the server's clock.
func (h *bindEvidenceHolder) started(at time.Time) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.processStart = at
}

// acquire is the acquisition under way, or a new one where none is: every attempt to bind from the
// last successful bind until the next belongs to one acquisition. A nil holder answers nil, which
// keeps no evidence.
func (h *bindEvidenceHolder) acquire() *bindAcquisition {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.acquiring == nil {
		h.acquisitions++
		h.acquiring = &bindAcquisition{holder: h, ordinal: h.acquisitions}
	}
	return h.acquiring
}

// evidence is the evidence of the latest successful bind, nil before the first or for a nil holder.
func (h *bindEvidenceHolder) evidence() *bindEvidence {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.latest
}

// holderEpoch is the count of acquisition reads that found another process holding the binding.
// A mark and a later holder read are ordered under mu; completing a bind does not move it.
func (h *bindEvidenceHolder) holderEpoch() uint64 {
	if h == nil {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.epoch
}

// bindAcquisition is one acquisition of the machine's binding: the attempts to bind from the last
// successful bind until the next one succeeds. A nil acquisition keeps nothing.
type bindAcquisition struct {
	holder *bindEvidenceHolder
	// ordinal is the acquisition's place among the process's acquisitions, from 1.
	ordinal uint64
	// held is the first read of the acquisition that found another process holding the binding;
	// a later read that finds the durable unbound or missing leaves it. last is the latest read
	// of the acquisition that was answered. Both under holder.mu.
	held, last *bindRead
}

// read takes info, a read of the durable an attempt of the acquisition made, whose answer the
// server wrote at at, own being the subject of this process's subscription then: the acquisition's
// first read that found another process holding the binding is kept as its evidence, and every
// read as its latest. Each holder read advances the marks' epoch at the read, not at the eventual
// bind, and reports the observation build's bind-holder-read under the same lock, so a test can
// distinguish a holder read before a mark from one after it.
func (a *bindAcquisition) read(info *nats.ConsumerInfo, at time.Time, own string) {
	if a == nil || info == nil {
		return
	}
	read := &bindRead{found: true, pushBound: info.PushBound, deliverSubject: info.Config.DeliverSubject, created: info.Created, readAt: at, source: bindReadConsumerInfo}
	a.holder.mu.Lock()
	defer a.holder.mu.Unlock()
	a.last = read
	if heldElsewhere(info, own) {
		a.holder.epoch++
		if a.held == nil {
			a.held = read
		}
		observeBindHolderRead(a.ordinal)
	}
}

// readMissing takes a read of the durable an attempt of the acquisition made that answered not
// found, at being the time the server wrote on the stream info answer read after it, since a
// not-found answer carries none: the acquisition's latest read, and never holder evidence.
func (a *bindAcquisition) readMissing(at time.Time) {
	if a == nil {
		return
	}
	a.holder.mu.Lock()
	defer a.holder.mu.Unlock()
	a.last = &bindRead{readAt: at, source: bindReadStreamInfo}
}

// bound is the acquisition's successful bind, own being the deliver subject of the subscription
// it made: it publishes the bind's evidence, under a new bind id, as the holder's latest, and
// writes the bind's record, before the bind's caller calls setOwned(true), and ends the
// acquisition, so the next attempt to bind starts one of its own.
func (a *bindAcquisition) bound(own string) {
	if a == nil {
		return
	}
	h := a.holder
	h.mu.Lock()
	read := a.held
	if read == nil {
		read = a.last
	}
	evidence := &bindEvidence{bindID: nuid.Next(), acquisition: a.ordinal, heldBefore: h.bound, holder: a.held, read: read, deliverSubject: own, processStart: h.processStart}
	h.latest = evidence
	h.metric.positive = h.metricNowLocked()
	h.bound = true
	h.acquiring = nil
	h.mu.Unlock()
	h.log.bind(evidence)
}

// relayMoveJudgment is a relay's move judgment, made once at its first successful consumer start
// (sessionRelays.relayStarted) and kept unchanged for the relay's life: its result and the inputs
// it read, so neither a later bind of the process, nor the cancel of the relay's run, nor a gain's
// session list cleared after the start changes the judgment or the count.
type relayMoveJudgment struct {
	// kind is the move the start counted, moveMachine or moveBinding, and "" for none.
	kind string
	// bind is the evidence of the bind whose gain started the relay, nil for a relay no gain
	// started.
	bind *bindEvidence
	// consumerCreated and consumerDelivered are the session's consumer as the start read it before
	// it kept or recreated it (bus.SessionConsumerStart.PriorCreated, PriorSent), zero where it
	// found none.
	consumerCreated   time.Time
	consumerDelivered uint64
}

// judgeMove is the move judgment of start, the first successful consumer start of a relay that the
// gain of bind started (nil for a relay no gain started), marked saying the start took a machine
// mark of the session that counts under the current bind epoch (relayMoveMarks.take). A machine
// mark comes before the bind's judgment, so one start counts one kind.
func judgeMove(marked bool, bind *bindEvidence, start bus.SessionConsumerStart) relayMoveJudgment {
	judgment := relayMoveJudgment{bind: bind, consumerCreated: start.PriorCreated, consumerDelivered: start.PriorSent}
	switch {
	case marked:
		judgment.kind = moveMachine
	case bind.countsMove(start.PriorCreated, start.PriorSent):
		judgment.kind = moveBinding
	}
	return judgment
}
