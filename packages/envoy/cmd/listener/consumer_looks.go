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

// consumerLook is what one call on a session's consumer read and did. findsNothing says that the
// call is no look: what it did counts, and what it read does not.
type consumerLook struct {
	by             consumerLooker
	steps          []bus.SessionConsumerStep
	start          bus.SessionConsumerStart
	findsNothing   bool
	relayID, runID string
}

func (l consumerLook) foundNone() bool {
	return slices.ContainsFunc(l.steps, func(step bus.SessionConsumerStep) bool { return step.Kind == bus.ConsumerMissing })
}

// begunReplacement is a replacement that a pass of the relay began. It explains one consumer: the
// one that its create was answered with, or else the first that a look finds. A look that finds the
// old consumer again ends it too, since the call that reads it gives the replacement up.
type begunReplacement struct {
	reason, relayID, runID string
}

type sentCreate struct {
	*bus.SentCreate
	by             consumerLooker
	relayID, runID string
	finishes       *begunReplacement
}

// openCreatesKept bounds the creates with no answer that a session keeps while no look finds a
// consumer. A relay that never gets an answer sends one more at each retry.
const openCreatesKept = 4

// keepCreate adds a create, and drops those that made nothing and the oldest past openCreatesKept.
func keepCreate[T any](creates []T, create T, of func(T) *bus.SentCreate) []T {
	creates = slices.DeleteFunc(creates, func(held T) bool { return !of(held).Open() && of(held).MadeAt().IsZero() })
	creates = append(creates, create)
	return creates[max(0, len(creates)-openCreatesKept):]
}

type consumerSeen struct {
	created       time.Time
	none, missing bool
	revision      uint64
	ended         time.Time
	began         *begunReplacement
	creates       []sentCreate
}

// replacing reports whether the begun replacement still has no consumer, as far as its creates tell.
func (s *consumerSeen) replacing() bool {
	return s.began != nil && !slices.ContainsFunc(s.creates, func(create sentCreate) bool {
		return create.finishes == s.began && !create.MadeAt().IsZero()
	})
}

func (s *consumerSeen) step(look consumerLook, step bus.SessionConsumerStep) {
	switch step.Kind {
	case bus.ConsumerMissing:
		if !step.Open || !s.replacing() {
			s.began, s.missing = nil, true
		}
	case bus.ConsumerReplaced:
		s.began = &begunReplacement{reason: metrics.Other, relayID: look.relayID, runID: look.runID}
		if step.Prior.Redeliver {
			s.began.reason = consumerRestartRedeliver
		}
	case bus.ConsumerCreateSent:
		create := sentCreate{SentCreate: step.Create, by: look.by, relayID: look.relayID, runID: look.runID, finishes: s.began}
		s.creates = keepCreate(s.creates, create, func(held sentCreate) *bus.SentCreate { return held.SentCreate })
	}
}

// maker is the create of this listener that made the consumer: the one that was answered with it,
// or else the last with no answer that can have made it.
func (s *consumerSeen) maker(name string, created time.Time) *sentCreate {
	var open *sentCreate
	for i := range s.creates {
		create := &s.creates[i]
		switch {
		case !create.Made(name, created):
		case !create.MadeAt().IsZero():
			return create
		default:
			open = create
		}
	}
	return open
}

func (s *consumerSeen) recreated(name string, created time.Time) (string, relayRecreation) {
	recreation := relayRecreation{created: created}
	made := s.maker(name, created)
	if made != nil {
		recreation.streamID, recreation.lastSeq = made.Plan.StreamID, made.Plan.LastSeq
		recreation.relayID, recreation.runID = made.relayID, made.runID
	}
	explained := s.replacing() || s.began != nil && made != nil && made.finishes == s.began && !made.MadeAt().IsZero()
	if explained {
		recreation.relayID, recreation.runID = s.began.relayID, s.began.runID
	}
	reason := metrics.Other
	switch {
	case made != nil && (made.by == lookRepair || made.by == lookRepairAfterDelete):
		reason = consumerRestartRepair
	case explained:
		reason = s.began.reason
	case s.none || s.missing:
		reason = consumerRestartLost
	}
	return reason, recreation
}

type relayRan struct {
	relayID, runID    string
	lastSeq, boundary uint64
}

// relayRecreation is a counted restart whose record is not written yet. The ids, the stream and its
// last sequence are empty where no call of this listener gives them, and the relay that writes the
// record, or that ran last, gives its own.
type relayRecreation struct {
	sessionID, relayID, runID, streamID string
	created                             time.Time
	lastSeq, boundary                   uint64
}

func (r relayRecreation) by(ran relayRan) relayRecreation {
	r.relayID, r.runID = cmp.Or(r.relayID, ran.relayID), cmp.Or(r.runID, ran.runID)
	r.lastSeq, r.boundary = cmp.Or(r.lastSeq, ran.lastSeq), ran.boundary
	return r
}

type relayCreate struct {
	create *bus.SentCreate
	prior  bus.SessionConsumerStart
}

// relayMemory is what the listener keeps of a session for the relay that runs, and which one ran
// last. It outlives what a look last found, since a session can move away and back while one relay
// goes on.
type relayMemory struct {
	running string
	ran     relayRan
	gone    bool
	prior   bus.SessionConsumerStart
	creates []relayCreate
	made    []bus.SessionConsumerStart
	owed    []relayRecreation
}

func (r *relayMemory) step(step bus.SessionConsumerStep) {
	switch step.Kind {
	case bus.ConsumerReplaced:
		r.prior = step.Prior
	case bus.ConsumerCreateSent:
		r.creates = keepCreate(r.creates, relayCreate{create: step.Create, prior: r.prior}, func(held relayCreate) *bus.SentCreate { return held.create })
	}
}

// closes ends the relay's creates at the first look, or start, that finds a consumer: the relay's
// next start takes its boundary and its gap from those that made one. Under fixed names every later
// consumer has the name of a create that got no answer, so such a create is used once.
func (r *relayMemory) closes(name string, created time.Time) {
	for _, sent := range r.creates {
		if !sent.create.MadeAt().IsZero() || sent.create.Made(name, created) {
			made := sent.create.Plan
			made.CreatedAt = cmp.Or(sent.create.MadeAt(), created)
			made.PriorDelivered, made.PriorCreated, made.PriorSent = sent.prior.PriorDelivered, sent.prior.PriorCreated, sent.prior.PriorSent
			r.made = append(r.made, made)
		}
	}
	r.creates, r.prior = nil, bus.SessionConsumerStart{}
}

type consumerLooks struct {
	relayed   func(session.SessionEntry) bool
	relays    func(sessionID string) (ours bool, why relayCancelReason, revision uint64)
	restarted func(reason string)
	write     func([]relayRecreation)
	onLook    func(consumerLook)

	mu        sync.Mutex
	keepEnded time.Duration
	seen      map[string]*consumerSeen
	memories  map[string]*relayMemory
	holds     int
	called    map[string]struct{}
}

func (l *consumerLooks) memoryLocked(sessionID string) *relayMemory {
	memory := l.memories[sessionID]
	if memory == nil {
		memory = &relayMemory{}
		if l.memories == nil {
			l.memories = map[string]*relayMemory{}
		}
		l.memories[sessionID] = memory
	}
	return memory
}

func (l *consumerLooks) seenLocked(sessionID string, look consumerLook) (seen *consumerSeen, finds bool) {
	if l.relays == nil {
		return nil, false
	}
	seen = l.seen[sessionID]
	ours, why, revision := l.relays(sessionID)
	ended := seen != nil && !seen.ended.IsZero()
	switch {
	case look.findsNothing:
		return seen, false
	case look.by == lookDelete:
		return seen, seen != nil && (ended || why == relayCancelSessionGone)
	case !ours:
		return seen, false
	}
	if seen == nil || ended && !(look.by == lookRepairAfterDelete && look.foundNone()) {
		if l.seen == nil {
			l.seen = map[string]*consumerSeen{}
		}
		seen = &consumerSeen{}
		l.seen[sessionID] = seen
	}
	seen.revision, seen.ended = revision, time.Time{}
	l.memoryLocked(sessionID).gone = false
	return seen, true
}

// look takes a call on a session's consumer. Its caller holds the session's lock since before the
// call read the consumer, so looks come in the order of their reads.
func (l *consumerLooks) look(sessionID string, look consumerLook) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calledLocked(sessionID)
	if l.onLook != nil {
		l.onLook(look)
	}
	seen, finds := l.seenLocked(sessionID, look)
	memory := l.memories[sessionID]
	runs := memory != nil && look.relayID != "" && memory.running == look.relayID
	find := func(name string, created time.Time) {
		if !finds || created.IsZero() {
			return
		}
		memory.closes(name, created)
		if !seen.created.Equal(created) {
			if seen.none || !seen.created.IsZero() {
				reason, recreation := seen.recreated(name, created)
				recreation.sessionID = sessionID
				l.restarted(reason)
				memory.owed = append(memory.owed, recreation)
			}
		}
		*seen = consumerSeen{created: created, revision: seen.revision, ended: seen.ended}
	}
	for _, step := range look.steps {
		if step.Kind == bus.ConsumerFound {
			find(step.Name, step.CreatedAt)
			continue
		}
		if seen != nil {
			seen.step(look, step)
		}
		if runs {
			memory.step(step)
		}
	}
	find(look.start.Name, look.start.CreatedAt)
}

func (l *consumerLooks) foundNone(sessionID string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if seen, looks := l.seenLocked(sessionID, consumerLook{by: lookRestart}); looks {
		seen.none, seen.began = true, nil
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
		var owed []relayRecreation
		if memory := l.memories[change.SessionID]; memory != nil && change.Entry == nil {
			memory.gone = true
			owed = l.leaveLocked(change.SessionID)
		}
		l.mu.Unlock()
		l.writeOwed(owed)
		return
	}
	ours, why, _ := l.relays(change.SessionID)
	if ours && change.Revision < seen.revision {
		l.mu.Unlock()
		return
	}
	if change.Entry == nil {
		if seen.ended.IsZero() {
			seen.ended = now()
		}
		if why != relayCancelBindingLost {
			l.mu.Unlock()
			return
		}
	}
	owed := l.dropLocked(change.SessionID)
	l.mu.Unlock()
	l.writeOwed(owed)
}

// leaveLocked returns the records that a session which the listener forgets is owed. A relay that
// runs writes them itself, at its next start or its end.
func (l *consumerLooks) leaveLocked(sessionID string) []relayRecreation {
	memory := l.memories[sessionID]
	if memory == nil || memory.running != "" {
		return nil
	}
	if memory.gone {
		delete(l.memories, sessionID)
	}
	owed := memory.owed
	memory.owed = nil
	for i, recreation := range owed {
		owed[i] = recreation.by(memory.ran)
	}
	return owed
}

func (l *consumerLooks) dropLocked(sessionID string) []relayRecreation {
	seen := l.seen[sessionID]
	if memory := l.memories[sessionID]; memory != nil && seen != nil && !seen.ended.IsZero() {
		memory.gone = true
	}
	delete(l.seen, sessionID)
	return l.leaveLocked(sessionID)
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

func (l *consumerLooks) forgetWhere(drops func(*consumerSeen) bool) {
	var owed []relayRecreation
	l.mu.Lock()
	for sessionID, seen := range l.seen {
		if drops(seen) {
			owed = append(owed, l.dropLocked(sessionID)...)
		}
	}
	l.mu.Unlock()
	l.writeOwed(owed)
}

func (l *consumerLooks) forgetAll() {
	l.forgetWhere(func(*consumerSeen) bool { return true })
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
	l.forgetWhere(func(seen *consumerSeen) bool {
		return !seen.ended.IsZero() && now.Sub(seen.ended) >= l.keepEnded
	})
}

func (l *consumerLooks) remembers(sessionID string) bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.seen[sessionID] != nil
}

func (l *consumerLooks) relayBegins(sessionID, relayID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	memory := l.memoryLocked(sessionID)
	memory.running, memory.prior, memory.creates, memory.made = relayID, bus.SessionConsumerStart{}, nil, nil
}

// relayStarts returns the relay's own creates that made a consumer since its last start, and the
// restarts whose records this start writes.
func (l *consumerLooks) relayStarts(sessionID, relayID string, start bus.SessionConsumerStart) (made []bus.SessionConsumerStart, owed []relayRecreation) {
	l.mu.Lock()
	defer l.mu.Unlock()
	memory := l.memories[sessionID]
	if memory == nil || memory.running != relayID || start.StreamID == "" {
		return nil, nil
	}
	memory.closes(start.Name, start.CreatedAt)
	made, owed = memory.made, memory.owed
	memory.made, memory.owed = nil, nil
	return made, owed
}

func (l *consumerLooks) relayRan(sessionID string, ran relayRan) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if memory := l.memories[sessionID]; memory != nil && memory.running == ran.relayID {
		memory.ran = ran
	}
}

// relayEnds ends the relay's hold on the session, and returns the records that it then writes.
func (l *consumerLooks) relayEnds(sessionID, relayID string) []relayRecreation {
	l.mu.Lock()
	defer l.mu.Unlock()
	memory := l.memories[sessionID]
	if memory == nil || memory.running != relayID {
		return nil
	}
	memory.running, memory.prior, memory.creates, memory.made = "", bus.SessionConsumerStart{}, nil, nil
	return l.leaveLocked(sessionID)
}

// holdCalls keeps which sessions' consumers this listener calls, until every hold is released. A
// list of the consumers that was made under the hold is no longer true for those sessions.
func (l *consumerLooks) holdCalls() (release func()) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.holds++; l.called == nil {
		l.called = map[string]struct{}{}
	}
	return sync.OnceFunc(func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.holds--; l.holds == 0 {
			l.called = nil
		}
	})
}

func (l *consumerLooks) calledLocked(sessionID string) {
	if l.called != nil {
		l.called[sessionID] = struct{}{}
	}
}

// calls records that a call of this listener on the session's consumer ended.
func (l *consumerLooks) calls(sessionID string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calledLocked(sessionID)
}

func (l *consumerLooks) hasCalled(sessionID string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, called := l.called[sessionID]
	return called
}
