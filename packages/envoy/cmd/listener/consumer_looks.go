package main

import (
	"cmp"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
)

type consumerLooker int

const (
	lookRestart consumerLooker = iota
	lookRegistration
	lookRepair
	lookRepairAfterDelete
	lookDelete
)

type consumerLook struct {
	by           consumerLooker
	steps        []bus.SessionConsumerStep
	start        bus.SessionConsumerStart
	findsNothing bool
	pauses       bool
	relay        *relayLooks
	runID        string
}

func (l consumerLook) foundNone() bool {
	return slices.ContainsFunc(l.steps, func(step bus.SessionConsumerStep) bool { return step.Kind == bus.ConsumerMissing })
}

type lookEnd uint8

const (
	lookEndsUnknown lookEnd = iota
	lookEndsWithNone
	lookEndsWithOne
)

func (l consumerLook) ends() lookEnd {
	switch {
	case !l.start.CreatedAt.IsZero():
		return lookEndsWithOne
	case l.pauses:
		return lookEndsWithNone
	}
	for _, step := range slices.Backward(l.steps) {
		switch {
		case step.Kind == bus.ConsumerMissing:
			return lookEndsWithNone
		case step.Kind == bus.ConsumerReplaced:
			return lookEndsUnknown
		case step.Kind == bus.ConsumerFound && !step.CreatedAt.IsZero():
			return lookEndsWithOne
		}
	}
	return lookEndsUnknown
}

func (l consumerLook) relayID() string {
	if l.relay == nil {
		return ""
	}
	return l.relay.id
}

func (l consumerLook) called() (found calledConsumer, learned bool) {
	switch {
	case l.by == lookDelete || l.pauses:
		return calledConsumer{}, true
	case !l.start.CreatedAt.IsZero():
		return calledConsumer{name: l.start.Name, created: l.start.CreatedAt}, true
	case len(l.steps) == 0:
		return calledConsumer{}, false
	}
	last := l.steps[len(l.steps)-1]
	return calledConsumer{name: last.Name, created: last.CreatedAt}, true
}

type begunReplacement struct {
	reason, relayID, runID string
	replaces               time.Time
	before                 *begunReplacement
}

func (b *begunReplacement) explains(created time.Time) *begunReplacement {
	for b != nil && b.replaces.Equal(created) {
		b = b.before
	}
	return b
}

type sentCreate struct {
	*bus.SentCreate
	by             consumerLooker
	relayID, runID string
	finishes       *begunReplacement
	prior          bus.SessionConsumerStart
}

const openCreatesKept = 256

func keepCreate(creates []sentCreate, create sentCreate) []sentCreate {
	creates = slices.DeleteFunc(creates, func(held sentCreate) bool { return !held.Open() && held.MadeAt().IsZero() })
	creates = append(creates, create)
	open := 0
	for _, held := range creates {
		if held.Open() {
			open++
		}
	}
	if open > openCreatesKept {
		oldest := slices.IndexFunc(creates, sentCreate.Open)
		creates = slices.Delete(creates, oldest, oldest+1)
	}
	return creates
}

type consumerSeen struct {
	looked        bool
	created       time.Time
	none, missing bool
	order         uint64
	ended         time.Time
	began         *begunReplacement
	creates       []sentCreate
	owed          []relayRecreation
}

func (s *consumerSeen) finishBegun() {
	if slices.ContainsFunc(s.creates, func(create sentCreate) bool { return create.finishes == s.began && !create.MadeAt().IsZero() }) {
		s.began = nil
	}
}

func (s *consumerSeen) step(look consumerLook, step bus.SessionConsumerStep) {
	s.finishBegun()
	switch step.Kind {
	case bus.ConsumerMissing:
		if !step.Open || s.began == nil {
			s.began, s.missing = nil, true
		}
	case bus.ConsumerReplaced:
		replaces := step.Prior.PriorCreated
		s.began = &begunReplacement{reason: metrics.Other, relayID: look.relayID(), runID: look.runID, replaces: replaces, before: s.began.explains(replaces)}
		if step.Prior.Redeliver {
			s.began.reason = consumerRestartRedeliver
		}
	case bus.ConsumerCreateSent:
		s.creates = keepCreate(s.creates, sentCreate{SentCreate: step.Create, by: look.by, relayID: look.relayID(), runID: look.runID, finishes: s.began})
	}
}

func (s *consumerSeen) maker(name string, created time.Time) (maker *sentCreate) {
	for i := range slices.Backward(s.creates) {
		create := &s.creates[i]
		if create.MadeAt().Equal(created) {
			return create
		}
		if maker == nil && create.Made(name, created) {
			maker = create
		}
	}
	return maker
}

func (s *consumerSeen) recreated(name string, created time.Time) (string, relayRecreation) {
	s.finishBegun()
	recreation, began := relayRecreation{created: created}, s.began.explains(created)
	made := s.maker(name, created)
	if made != nil {
		recreation.streamID, recreation.lastSeq, recreation.read = made.Plan.StreamID, made.Plan.LastSeq, true
		recreation.relayID, recreation.runID = made.relayID, made.runID
		if !made.MadeAt().IsZero() {
			began = made.finishes
		}
	}
	if began != nil {
		recreation.relayID, recreation.runID = began.relayID, began.runID
	}
	reason := metrics.Other
	switch {
	case made != nil && (made.by == lookRepair || made.by == lookRepairAfterDelete):
		reason = consumerRestartRepair
	case began != nil:
		reason = began.reason
	case s.missing:
		reason = consumerRestartLost
	}
	return reason, recreation
}

type relayRan struct {
	relayID, runID    string
	lastSeq, boundary uint64
}

type relayRecreation struct {
	sessionID, relayID, runID, streamID string
	created                             time.Time
	read                                bool
	lastSeq, boundary                   uint64
}

func (r relayRan) writes(owed []relayRecreation) []relayRecreation {
	for i := range owed {
		recreation := &owed[i]
		recreation.relayID, recreation.runID = cmp.Or(recreation.relayID, r.relayID), cmp.Or(recreation.runID, r.runID)
		if recreation.boundary = r.boundary; !recreation.read {
			recreation.lastSeq = r.lastSeq
		}
	}
	return owed
}

type relayLooks struct {
	id      string
	prior   bus.SessionConsumerStart
	creates []sentCreate
	made    []bus.SessionConsumerStart
	owed    []relayRecreation
	ran     relayRan
	next    *relayLooks
	ended   bool
}

func (r *relayLooks) step(step bus.SessionConsumerStep) {
	switch step.Kind {
	case bus.ConsumerReplaced, bus.ConsumerMissing:
		if step.Prior.Created {
			r.prior = step.Prior
		}
	case bus.ConsumerCreateSent:
		r.creates = keepCreate(r.creates, sentCreate{SentCreate: step.Create, prior: r.prior})
	}
}

func (r *relayLooks) closes(name string, created time.Time) {
	for _, sent := range r.creates {
		if !sent.MadeAt().IsZero() || sent.Made(name, created) {
			made := sent.Plan
			made.CreatedAt = cmp.Or(sent.MadeAt(), created)
			made.PriorDelivered, made.PriorCreated, made.PriorSent = sent.prior.PriorDelivered, sent.prior.PriorCreated, sent.prior.PriorSent
			r.made = append(r.made, made)
		}
	}
	r.creates, r.prior = nil, bus.SessionConsumerStart{}
}

func (r *relayLooks) running() bool { return r != nil && !r.ended }

func (r *relayLooks) starts(ran relayRan) {
	r.ran = ran
	for next := r.next; next != nil && next.ran.relayID != next.id; next = next.next {
		next.ran = ran
	}
}

type consumerLooks struct {
	relayed   func(session.SessionEntry) bool
	relays    func(sessionID string) (ours bool, why relayCancelReason, order uint64)
	recorded  func(sessionID string) bool
	restarted func(reason string)
	write     func([]relayRecreation)
	onLook    func(consumerLook)

	mu        sync.Mutex
	keepEnded time.Duration
	deleting  map[string]int
	seen      map[string]*consumerSeen
	latest    map[string]*relayLooks
	holds     int
	called    map[string]calledConsumer
}

type calledConsumer struct {
	name    string
	created time.Time
}

func (c calledConsumer) is(name string, created time.Time) bool {
	return !created.IsZero() && c.name == name && c.created.Equal(created)
}

func (l *consumerLooks) seenLocked(sessionID string, look consumerLook) (seen *consumerSeen, finds bool) {
	if l.relays == nil {
		return nil, false
	}
	seen = l.seen[sessionID]
	ours, why, order := l.relays(sessionID)
	ended := seen != nil && !seen.ended.IsZero()
	switch {
	case look.by == lookDelete:
		return seen, seen != nil && seen.looked && (ended || why == relayCancelSessionGone)
	case !ours || look.findsNothing && seen != nil:
		return seen, false
	}
	if seen == nil || ended && !(look.by == lookRepairAfterDelete && look.foundNone()) {
		var owed []relayRecreation
		if seen != nil {
			owed = seen.owed
		}
		if l.seen == nil {
			l.seen = map[string]*consumerSeen{}
		}
		seen = &consumerSeen{order: order, owed: owed}
		l.seen[sessionID] = seen
	}
	if look.findsNothing {
		return seen, false
	}
	seen.looked, seen.order, seen.ended = true, order, time.Time{}
	return seen, true
}

func (l *consumerLooks) look(sessionID string, look consumerLook) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calledLocked(sessionID, look)
	if l.onLook != nil {
		l.onLook(look)
	}
	seen, finds := l.seenLocked(sessionID, look)
	relay := look.relay
	if !relay.running() {
		relay = l.latest[sessionID]
	}
	find := func(name string, created time.Time) {
		if created.IsZero() || !finds {
			return
		}
		if relay.running() {
			relay.closes(name, created)
		}
		if !seen.created.Equal(created) && (seen.none || !seen.created.IsZero()) {
			reason, recreation := seen.recreated(name, created)
			recreation.sessionID = sessionID
			l.restarted(reason)
			if relay.running() {
				relay.owed = append(relay.owed, recreation)
			} else {
				seen.owed = append(seen.owed, recreation)
			}
		}
		*seen = consumerSeen{looked: true, created: created, order: seen.order, ended: seen.ended, owed: seen.owed}
	}
	for _, step := range look.steps {
		if step.Kind == bus.ConsumerFound {
			find(step.Name, step.CreatedAt)
			continue
		}
		if seen != nil {
			seen.step(look, step)
		}
		if look.relay != nil {
			look.relay.step(step)
		}
	}
	find(look.start.Name, look.start.CreatedAt)
	switch {
	case !finds:
	case look.pauses:
		seen.none, seen.missing, seen.began = true, true, nil
	case look.by == lookRestart && look.ends() == lookEndsWithNone:
		seen.none = true
	}
}

func (l *consumerLooks) registered(sessionID string, replaced *session.SessionEntry, look *consumerLook) {
	if l == nil {
		return
	}
	if replaced == nil || !l.relayed(*replaced) {
		l.forget(sessionID)
	}
	if look != nil {
		l.look(sessionID, *look)
	}
}

func (l *consumerLooks) changed(change session.Change, now func() time.Time) {
	if change.Entry != nil && l.relayed(*change.Entry) {
		return
	}
	l.mu.Lock()
	seen := l.seen[change.SessionID]
	if seen == nil {
		l.leavesLocked(change.SessionID)
		l.mu.Unlock()
		return
	}
	if change.Order <= seen.order {
		l.mu.Unlock()
		return
	}
	if change.Entry == nil {
		if seen.ended.IsZero() {
			seen.ended = now()
		}
		if _, why, _ := l.relays(change.SessionID); why != relayCancelTermEnded {
			l.mu.Unlock()
			return
		}
	}
	owed := l.dropLocked(change.SessionID)
	l.mu.Unlock()
	l.writeOwed(owed)
}

func (l *consumerLooks) leavesLocked(sessionID string) {
	if l.seen[sessionID] == nil && !l.latest[sessionID].running() && l.recorded != nil && !l.recorded(sessionID) {
		delete(l.latest, sessionID)
	}
}

func (l *consumerLooks) dropLocked(sessionID string) (owed []relayRecreation) {
	if seen := l.seen[sessionID]; seen != nil {
		var ran relayRan
		if relay := l.latest[sessionID]; relay != nil {
			ran = relay.ran
		}
		owed = ran.writes(seen.owed)
	}
	delete(l.seen, sessionID)
	l.leavesLocked(sessionID)
	return owed
}

func (l *consumerLooks) writeOwed(owed []relayRecreation) {
	if len(owed) > 0 {
		l.write(owed)
	}
}

func (l *consumerLooks) forget(sessionID string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	owed := l.dropLocked(sessionID)
	l.mu.Unlock()
	l.writeOwed(owed)
}

func (l *consumerLooks) forgetWhere(drops func(string, *consumerSeen) bool) {
	var owed []relayRecreation
	l.mu.Lock()
	for sessionID, seen := range l.seen {
		if drops(sessionID, seen) {
			owed = append(owed, l.dropLocked(sessionID)...)
		}
	}
	l.mu.Unlock()
	l.writeOwed(owed)
}

func (l *consumerLooks) forgetAll() {
	if l == nil {
		return
	}
	l.forgetWhere(func(string, *consumerSeen) bool { return true })
}

func (l *consumerLooks) keepEndedFor(kept time.Duration) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.keepEnded = kept
}

func (l *consumerLooks) prune(now time.Time) {
	if l == nil {
		return
	}
	l.forgetWhere(func(sessionID string, seen *consumerSeen) bool {
		return !seen.ended.IsZero() && now.Sub(seen.ended) >= l.keepEnded && l.deleting[sessionID] == 0
	})
}

func (l *consumerLooks) keepThroughDelete(sessionIDs ...string) (done func()) {
	if l == nil {
		return func() {}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.deleting == nil {
		l.deleting = map[string]int{}
	}
	for _, sessionID := range sessionIDs {
		l.deleting[sessionID]++
	}
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		for _, sessionID := range sessionIDs {
			if l.deleting[sessionID]--; l.deleting[sessionID] == 0 {
				delete(l.deleting, sessionID)
			}
		}
	}
}

func (l *consumerLooks) remembers(sessionID string) bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.seen[sessionID] != nil
}

func (l *consumerLooks) relayBegins(sessionID, relayID string) *relayLooks {
	l.mu.Lock()
	defer l.mu.Unlock()
	relay := &relayLooks{id: relayID}
	if seen := l.seen[sessionID]; seen != nil {
		relay.owed, seen.owed = seen.owed, nil
	}
	if before := l.latest[sessionID]; before != nil {
		relay.ran, before.next = before.ran, relay
	}
	if l.latest == nil {
		l.latest = map[string]*relayLooks{}
	}
	l.latest[sessionID] = relay
	return relay
}

func (l *consumerLooks) relayStarts(relay *relayLooks, start bus.SessionConsumerStart) (made []bus.SessionConsumerStart, owed []relayRecreation) {
	if start.StreamID == "" {
		return nil, nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	relay.closes(start.Name, start.CreatedAt)
	made, owed = relay.made, relay.owed
	relay.made, relay.owed = nil, nil
	return made, owed
}

func (l *consumerLooks) relayRan(relay *relayLooks, ran relayRan) {
	l.mu.Lock()
	defer l.mu.Unlock()
	relay.starts(ran)
}

func (l *consumerLooks) relayEnds(sessionID string, relay *relayLooks) []relayRecreation {
	l.mu.Lock()
	defer l.mu.Unlock()
	owed := relay.ran.writes(relay.owed)
	relay.ended, relay.creates, relay.made, relay.owed = true, nil, nil, nil
	l.leavesLocked(sessionID)
	return owed
}

func (l *consumerLooks) holdCalls() (release func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.holds++; l.called == nil {
		l.called = map[string]calledConsumer{}
	}
	return sync.OnceFunc(func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.holds--; l.holds == 0 {
			l.called = nil
		}
	})
}

func (l *consumerLooks) calledLocked(sessionID string, look consumerLook) {
	if found, learned := look.called(); learned && l.called != nil {
		l.called[sessionID] = found
	}
}

func (l *consumerLooks) calls(sessionID string, look consumerLook) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calledLocked(sessionID, look)
}

func (l *consumerLooks) listStands(sessionID, name string, created time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	found, called := l.called[sessionID]
	return !called || found.is(name, created)
}
