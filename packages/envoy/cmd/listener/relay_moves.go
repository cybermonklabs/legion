package main

import (
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nuid"
)

const relayMovesMetric = "envoy_session_relay_moves_total"

const (
	moveMachine = "machine"
	moveBinding = "binding"
)

var relayMoveKinds = []string{moveMachine, moveBinding}

type relayMoveMarks struct {
	epoch func() uint64
	mu    sync.Mutex
	last  uint64
	marks map[string]relayMoveMark
}

type relayMoveMark struct {
	number  uint64
	stamped bool
	epoch   uint64
}

func (m *relayMoveMarks) bindEpoch() uint64 {
	if m.epoch == nil {
		return 0
	}
	return m.epoch()
}

func (m *relayMoveMarks) putLocked(sessionID string, mark relayMoveMark) uint64 {
	if m.marks == nil {
		m.marks = map[string]relayMoveMark{}
	}
	m.last++
	mark.number = m.last
	m.marks[sessionID] = mark
	return m.last
}

func (m *relayMoveMarks) set(sessionID string) uint64 {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.putLocked(sessionID, relayMoveMark{})
}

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

func (m *relayMoveMarks) cacheChanged(sessionID string) {
	if m == nil {
		return
	}
	epoch := m.bindEpoch()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.putLocked(sessionID, relayMoveMark{stamped: true, epoch: epoch})
}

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

type registrationMove struct {
	marks         *relayMoveMarks
	registrations *relayRegistrations
	sessionID     string
	mark          uint64
	settled       bool
}

func (m *sessionDelivery) registrationMove(sessionID string) *registrationMove {
	r := &registrationMove{sessionID: sessionID}
	if m != nil {
		r.marks, r.registrations = m.moves, m.registrationsUnderWay
	}
	r.registrations.begin(sessionID)
	return r
}

func (r *registrationMove) marked() {
	if r != nil {
		r.mark = r.marks.set(r.sessionID)
	}
}

func (r *registrationMove) recorded() {
	if r != nil && r.mark != 0 {
		r.marks.stamp(r.sessionID, r.mark)
	}
}

func (r *registrationMove) answeredOK() {
	if r == nil || r.settled {
		return
	}
	r.settled = true
	r.registrations.end(r.sessionID)
}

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

const (
	bindReadConsumerInfo = "consumer_info"
	bindReadStreamInfo   = "stream_info"
	bindReadLease        = "lease"
)

type bindRead struct {
	found          bool
	pushBound      bool
	deliverSubject string
	created        time.Time
	readAt         time.Time
	source         string
}

func heldElsewhere(info *nats.ConsumerInfo, own string) bool {
	return info != nil && info.PushBound && info.Config.DeliverSubject != own
}

type bindEvidence struct {
	bindID         string
	acquisition    uint64
	heldBefore     bool
	holder         *bindRead
	read           *bindRead
	deliverSubject string
	processStart   time.Time
}

const (
	bindBranchSame   = "same"
	bindBranchHolder = "holder"
	bindBranchNone   = "none"
)

func (e *bindEvidence) branch() string {
	switch {
	case e.holder != nil:
		return bindBranchHolder
	case e.heldBefore:
		return bindBranchSame
	}
	return bindBranchNone
}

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

type bindEvidenceHolder struct {
	log          *relayLog
	mu           sync.Mutex
	epoch        uint64
	processStart time.Time
	acquiring    *bindAcquisition
	acquisitions uint64
	bound        bool
	latest       *bindEvidence
}

func (h *bindEvidenceHolder) started(at time.Time) {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.processStart = at
}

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

func (h *bindEvidenceHolder) evidence() *bindEvidence {
	if h == nil {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.latest
}

func (h *bindEvidenceHolder) heldBetween() {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.epoch++
}

func (h *bindEvidenceHolder) holderEpoch() uint64 {
	if h == nil {
		return 0
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.epoch
}

type bindAcquisition struct {
	holder     *bindEvidenceHolder
	ordinal    uint64
	held, last *bindRead
	otherBuild func(*nats.ConsumerInfo) bool
	between    *leaseBetween
}

func (a *bindAcquisition) read(info *nats.ConsumerInfo, at time.Time, own string) {
	if a == nil || info == nil {
		return
	}
	read := &bindRead{found: true, pushBound: info.PushBound, deliverSubject: info.Config.DeliverSubject, created: info.Created, readAt: at, source: bindReadConsumerInfo}
	a.holder.mu.Lock()
	defer a.holder.mu.Unlock()
	if a.holder.acquiring != a {
		return
	}
	a.last = read
	if heldElsewhere(info, own) && (a.otherBuild == nil || a.otherBuild(info)) {
		a.holder.epoch++
		if a.held == nil || a.held.source == bindReadLease {
			a.held = read
		}
		observeBindHolderRead(a.ordinal)
	}
}

func (a *bindAcquisition) underLease(between *leaseBetween, otherBuild func(*nats.ConsumerInfo) bool) {
	if a == nil {
		return
	}
	h := a.holder
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.acquiring != a {
		return
	}
	a.between = between
	switch {
	case !h.bound:
	case between == nil:
		own := h.latest.deliverSubject
		a.otherBuild = func(info *nats.ConsumerInfo) bool {
			return info.Config.DeliverSubject != own || otherBuild(info)
		}
	case !between.unread:
		a.held = &bindRead{found: true, deliverSubject: between.deliverSubject, readAt: between.readAt, source: bindReadLease}
		observeBindHolderRead(a.ordinal)
	}
}

func (a *bindAcquisition) readMissing(at time.Time) {
	if a == nil {
		return
	}
	a.holder.mu.Lock()
	defer a.holder.mu.Unlock()
	if a.holder.acquiring == a {
		a.last = &bindRead{readAt: at, source: bindReadStreamInfo}
	}
}

func (a *bindAcquisition) discard() {
	if a == nil {
		return
	}
	h := a.holder
	h.mu.Lock()
	if h.acquiring == a {
		h.acquiring = nil
	}
	h.mu.Unlock()
}

func (a *bindAcquisition) bound(own string) {
	if a == nil {
		return
	}
	h := a.holder
	h.mu.Lock()
	if h.acquiring != a {
		h.mu.Unlock()
		return
	}
	read := a.held
	if read == nil {
		read = a.last
	}
	evidence := &bindEvidence{bindID: nuid.Next(), acquisition: a.ordinal, heldBefore: h.bound, holder: a.held, read: read, deliverSubject: own, processStart: h.processStart}
	h.latest = evidence
	h.bound = true
	h.acquiring = nil
	h.mu.Unlock()
	h.log.bind(evidence)
}

type relayMoveJudgment struct {
	kind              string
	bind              *bindEvidence
	consumerCreated   time.Time
	consumerDelivered uint64
}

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
