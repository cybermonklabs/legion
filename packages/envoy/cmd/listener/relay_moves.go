// The moves of the session relays (docs/architecture.md, "Moves"): envoy_session_relay_moves_total
// counts each relay start that takes a session over from another listener, once, by kind. A relay
// judges its move once, at its first successful consumer start, and keeps the judgment, its inputs
// and its result, unchanged for its life (relayMoveJudgment). The judgment reads two things: the
// mark a registration set by session, before its entry write, where the session's previous entry
// named consumer delivery on another machine id (relayMoveMarks); and the evidence of the bind
// whose gain started the relay (bindEvidence), which each successful bind publishes into the
// listener's holder (bindEvidenceHolder) before it calls setOwned(true), and which the relay loop
// copies into each relay that gain starts. No move writes a log line.

package main

import (
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
)

// relayMovesMetric is the series of the relays' moves, by kind.
const relayMovesMetric = "envoy_session_relay_moves_total"

// The kinds envoy_session_relay_moves_total counts a move by, each written at 0 from the start.
const (
	// moveMachine: the session's previous relay ran on another machine. The registration that
	// started this relay found the session's previous entry naming consumer delivery on another
	// machine id (relayMoveMarks).
	moveMachine = "machine"
	// moveBinding: the session's previous relay ran in another process of this machine, whose
	// binding this process took, an estimate the bind's evidence judges (bindEvidence.countsMove).
	moveBinding = "binding"
)

// relayMoveKinds is the fixed list of envoy_session_relay_moves_total's kind label.
var relayMoveKinds = []string{moveMachine, moveBinding}

// relayMoveMarks is, by session, the mark of the latest registration whose previous entry named
// consumer delivery on another machine id. A registration sets its mark before its entry write,
// since that write can start the session's relay through the cache's watch before the registration
// tells the relay (sessionRelays.onChange); the relay's first successful consumer start takes the
// mark and counts the move (judgeMove), and a registration answered anything but 200 clears its
// own mark where no relay took it (registrationMove). A nil relayMoveMarks keeps no mark: a
// delivery with no relay.
type relayMoveMarks struct {
	mu    sync.Mutex
	last  uint64
	marks map[string]uint64
}

// set marks sessionID as moved here from another machine, and returns the mark, which only a later
// registration's mark replaces.
func (m *relayMoveMarks) set(sessionID string) uint64 {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.marks == nil {
		m.marks = map[string]uint64{}
	}
	m.last++
	m.marks[sessionID] = m.last
	return m.last
}

// clear drops sessionID's mark where it is still mark: no relay took it, and no later registration
// replaced it.
func (m *relayMoveMarks) clear(sessionID string, mark uint64) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.marks[sessionID] == mark {
		delete(m.marks, sessionID)
	}
}

// take drops sessionID's mark and reports whether there was one.
func (m *relayMoveMarks) take(sessionID string) bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	_, marked := m.marks[sessionID]
	delete(m.marks, sessionID)
	return marked
}

// registrationMove is one registration's part in its session's machine mark (relayMoveMarks): the
// mark its pass set before the entry write, which a 200 leaves for the relay's first start to take
// and any other answer clears where no relay took it. subscribeHandler makes one for each
// registration and settles it once, as it settles the registration's gap mark (registrationGap):
// answerRegistration where it writes the 200, and the handler's deferred settle on every other
// answer.
type registrationMove struct {
	marks     *relayMoveMarks
	sessionID string
	mark      uint64
	settled   bool
}

// registrationMove is the part of sessionID's registration in the session's machine mark, on the
// marks of m's relay (sessionDelivery.moves); a delivery with no relay keeps none.
func (m *sessionDelivery) registrationMove(sessionID string) *registrationMove {
	r := &registrationMove{sessionID: sessionID}
	if m != nil {
		r.marks = m.moves
	}
	return r
}

// marked is a pass of the registration whose previous entry named consumer delivery on another
// machine id, before its entry write.
func (r *registrationMove) marked() {
	if r != nil {
		r.mark = r.marks.set(r.sessionID)
	}
}

// answeredOK is the registration's 200, about to be written: its mark stays for the relay's first
// start.
func (r *registrationMove) answeredOK() {
	if r != nil {
		r.settled = true
	}
}

// refused settles a registration that answered anything but 200: its mark clears, unless a relay
// took it already, whose start did take the session over.
func (r *registrationMove) refused() {
	if r == nil || r.settled {
		return
	}
	r.settled = true
	if r.mark != 0 {
		r.marks.clear(r.sessionID, r.mark)
	}
}

// bindReadConsumerInfo is the source of a read's time that is the "ts" of the durable's own info
// answer (bus.Client.ConsumerInfoWithTime).
const bindReadConsumerInfo = "consumer_info"

// bindHolderRead is a read of the machine's durable, in one acquisition of its binding, that found
// another process holding the binding (heldElsewhere). It names no process: the answer names none,
// and the processes that bind one durable share its deliver subject.
type bindHolderRead struct {
	// deliverSubject and created are the durable's deliver subject and the server's time of its
	// creation, as the answer reads them.
	deliverSubject string
	created        time.Time
	// readAt is the time the server wrote on the answer, and source where that time comes from
	// (bindReadConsumerInfo).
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
// gain it starts (sessionRelays.gain), and each of those relays judges its binding move by it.
type bindEvidence struct {
	// heldBefore is set where this process held the binding before this bind: a rebind of the same
	// process.
	heldBefore bool
	// holder is the first read of the bind's acquisition that found another process holding the
	// binding, nil where none did.
	holder *bindHolderRead
	// processStart is the server's time at this process's start (bindEvidenceHolder.started).
	processStart time.Time
}

// countsMove reports whether a relay of the gain e started takes its session over from another
// process of this machine, by the session's consumer as the relay's first start read it before it
// kept or recreated it: created, the server's time of its creation, and delivered, how many
// deliveries it made, both zero where the start found no consumer. A rebind of the same process
// counts none. A first bind that found another process holding the binding counts every relay of
// its gain, a session registered through this process before the bind among them, since the
// holder relays a registration made through any process of its machine. A first bind that found
// none counts a relay whose consumer was created before this process started, by the server's
// clock, or has delivered a message. No local time stands in for the server's. A nil e, a relay
// no gain started or a gain no bind evidence came with, counts none.
func (e *bindEvidence) countsMove(created time.Time, delivered uint64) bool {
	switch {
	case e == nil || e.heldBefore:
		return false
	case e.holder != nil:
		return true
	}
	return delivered > 0 || (!created.IsZero() && created.Before(e.processStart))
}

// bindEvidenceHolder is the listener's holder of its binds' evidence, which the start's bind and
// the self-health monitor's rebinds share (bindListenerDurable, rebuildListenerDependencies): the
// acquisition under way, whose first read that found another holder stands through every polling
// attempt of it, and the evidence of the latest successful bind, which the relay loop reads at a
// gain (sessionRelays.loop) and copies into the gain's relays. A nil holder keeps nothing: a bind
// a test makes with no evidence.
type bindEvidenceHolder struct {
	mu sync.Mutex
	// processStart is the server's time at the process's start (started).
	processStart time.Time
	// acquiring is the acquisition under way, nil until the first attempt after a successful bind.
	acquiring *bindAcquisition
	// bound is set once a bind of this process succeeded.
	bound bool
	// latest is the evidence of the latest successful bind, nil before the first.
	latest *bindEvidence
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
		h.acquiring = &bindAcquisition{holder: h}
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

// bindAcquisition is one acquisition of the machine's binding: the attempts to bind from the last
// successful bind until the next one succeeds. A nil acquisition keeps nothing.
type bindAcquisition struct {
	holder *bindEvidenceHolder
	// held is the first read of the acquisition that found another process holding the binding;
	// a later read that finds the durable unbound or missing leaves it. Under holder.mu.
	held *bindHolderRead
}

// read takes info, a read of the durable an attempt of the acquisition made, whose answer the
// server wrote at at, own being the subject of this process's subscription then: the acquisition's
// first read that found another process holding the binding is kept as its evidence.
func (a *bindAcquisition) read(info *nats.ConsumerInfo, at time.Time, own string) {
	if a == nil || !heldElsewhere(info, own) {
		return
	}
	a.holder.mu.Lock()
	defer a.holder.mu.Unlock()
	if a.held == nil {
		a.held = &bindHolderRead{deliverSubject: info.Config.DeliverSubject, created: info.Created, readAt: at, source: bindReadConsumerInfo}
	}
}

// bound is the acquisition's successful bind: it publishes the bind's evidence as the holder's
// latest, before the bind's caller calls setOwned(true), and ends the acquisition, so the next
// attempt to bind starts one of its own.
func (a *bindAcquisition) bound() {
	if a == nil {
		return
	}
	h := a.holder
	h.mu.Lock()
	defer h.mu.Unlock()
	h.latest = &bindEvidence{heldBefore: h.bound, holder: a.held, processStart: h.processStart}
	h.bound = true
	h.acquiring = nil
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
// gain of bind started (nil for a relay no gain started), marked saying the start took a
// registration's machine mark of the session. A machine mark comes before the bind's judgment, so
// one start counts one kind.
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
