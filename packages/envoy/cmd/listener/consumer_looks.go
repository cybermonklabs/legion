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
	by             consumerLooker
	at             uint64
	steps          []bus.SessionConsumerStep
	start          bus.SessionConsumerStart
	findsNothing   bool
	relayID, runID string
}

func (l consumerLook) creates() bool {
	return slices.ContainsFunc(l.steps, func(step bus.SessionConsumerStep) bool { return step.Kind == bus.ConsumerCreateSent })
}

type consumerAttempt struct {
	by             consumerLooker
	plan           bus.SessionConsumerStart
	missing, sent  bool
	made           time.Time
	restart        string
	relayID, runID string
	unanswered     *consumerAttempt
}

type relayRan struct {
	relayID, runID    string
	lastSeq, boundary uint64
}

func (r relayRan) recreation(sessionID string, create landedCreate) relayRecreation {
	return relayRecreation{sessionID: sessionID, relayID: cmp.Or(create.relayID, r.relayID), runID: cmp.Or(create.runID, r.runID),
		lastSeq: cmp.Or(create.start.LastSeq, r.lastSeq), boundary: r.boundary}
}

type consumerSeen struct {
	created      time.Time
	none         bool
	at, revision uint64
	ended        time.Time
	attempt      *consumerAttempt
	owed         []landedCreate
}

func (s *consumerSeen) settle(created time.Time) {
	s.created, s.none, s.attempt = created, false, nil
}

func (s *consumerSeen) step(look consumerLook, step bus.SessionConsumerStep) {
	last := s.attempt
	switch step.Kind {
	case bus.ConsumerMissing:
		if last == nil {
			s.attempt = &consumerAttempt{by: look.by, missing: true}
		}
	case bus.ConsumerReplaced:
		s.attempt = &consumerAttempt{by: look.by, plan: step.Plan, restart: restartReason(step.Plan), relayID: look.relayID, runID: look.runID}
	case bus.ConsumerCreateSent:
		next := &consumerAttempt{by: look.by, plan: step.Plan, sent: true, missing: last != nil && last.missing, relayID: look.relayID, runID: look.runID}
		if last != nil && last.restart != "" {
			next.restart = last.restart
			next.plan.PriorCreated, next.plan.PriorSent, next.plan.PriorDelivered = last.plan.PriorCreated, last.plan.PriorSent, last.plan.PriorDelivered
			if look.by != lookRestart {
				next.relayID, next.runID = last.relayID, last.runID
			}
		}
		if last != nil && last.sent {
			next.unanswered, last.unanswered = last, nil
		}
		s.attempt = next
	case bus.ConsumerMade:
		if last != nil {
			last.sent, last.made = false, step.CreatedAt
		}
	case bus.ConsumerCreateRefused:
		if last != nil && last.unanswered != nil {
			s.attempt = last.unanswered
		} else if last != nil {
			last.sent = false
		}
	}
}

func (s *consumerSeen) recreated(created time.Time) (landedCreate, string) {
	attempt := s.attempt
	if attempt == nil {
		attempt = &consumerAttempt{}
	}
	made := attempt.sent || attempt.made.Equal(created)
	create := landedCreate{}
	if made {
		create = landedCreate{start: attempt.plan, relayID: attempt.relayID, runID: attempt.runID, own: attempt.by == lookRestart}
	}
	create.start.CreatedAt = created
	switch {
	case made && (attempt.by == lookRepair || attempt.by == lookRepairAfterDelete):
		return create, consumerRestartRepair
	case made && attempt.restart != "":
		return create, attempt.restart
	case s.none || attempt.missing:
		return create, consumerRestartLost
	}
	return create, metrics.Other
}

func restartReason(start bus.SessionConsumerStart) string {
	if start.Redeliver {
		return consumerRestartRedeliver
	}
	return metrics.Other
}

type consumerLooks struct {
	relayed   func(session.SessionEntry) bool
	relays    func(sessionID string) (ours bool, why relayCancelReason, revision uint64)
	restarted func(reason string)
	write     func([]relayRecreation)

	mu        sync.Mutex
	keepEnded time.Duration
	seen      map[string]*consumerSeen
	ran       map[string]relayRan
}

func (l *consumerLooks) seenLocked(sessionID string, look consumerLook) (seen *consumerSeen, finds bool) {
	seen = l.seen[sessionID]
	if l.relays == nil || seen != nil && look.at < seen.at {
		return nil, false
	}
	ours, why, revision := l.relays(sessionID)
	ended := seen != nil && !seen.ended.IsZero()
	switch {
	case look.findsNothing:
		if seen != nil {
			seen.at = look.at
		}
		return seen, false
	case look.by == lookDelete:
		if seen != nil && (ended || why == relayCancelSessionGone) {
			seen.at = look.at
			return seen, true
		}
		return seen, false
	case !ours:
		return seen, false
	}
	if seen == nil || ended && !(look.by == lookRepairAfterDelete && look.creates()) {
		fresh := &consumerSeen{}
		if seen != nil {
			fresh.owed = seen.owed
		}
		if l.seen == nil {
			l.seen = map[string]*consumerSeen{}
		}
		l.seen[sessionID], seen = fresh, fresh
	}
	seen.at, seen.revision, seen.ended = look.at, revision, time.Time{}
	return seen, true
}

func (l *consumerLooks) look(sessionID string, look consumerLook) []landedCreate {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	seen, looks := l.seenLocked(sessionID, look)
	if seen == nil {
		return nil
	}
	var creates []landedCreate
	finds := func(created time.Time) {
		if !looks || created.IsZero() {
			return
		}
		if !seen.created.Equal(created) && (seen.none || !seen.created.IsZero()) {
			create, reason := seen.recreated(created)
			l.restarted(reason)
			creates = append(creates, create)
		} else if create, _ := seen.recreated(created); create.own && !seen.created.Equal(created) {
			create.uncounted = true
			creates = append(creates, create)
		}
		seen.settle(created)
	}
	for _, step := range look.steps {
		if step.Kind == bus.ConsumerFound {
			finds(step.CreatedAt)
			continue
		}
		seen.step(look, step)
	}
	finds(look.start.CreatedAt)
	if look.by == lookRestart {
		return creates
	}
	seen.owed = append(seen.owed, creates...)
	return nil
}

func (l *consumerLooks) foundNone(sessionID string, at uint64) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if seen, looks := l.seenLocked(sessionID, consumerLook{by: lookRestart, at: at}); looks {
		seen.settle(seen.created)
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
		if change.Entry == nil {
			delete(l.ran, change.SessionID)
		}
		l.mu.Unlock()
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

func (l *consumerLooks) owedLocked(sessionID string) []relayRecreation {
	seen := l.seen[sessionID]
	if seen == nil {
		return nil
	}
	owed := make([]relayRecreation, 0, len(seen.owed))
	for _, create := range seen.owed {
		if !create.uncounted {
			owed = append(owed, l.ran[sessionID].recreation(sessionID, create))
		}
	}
	seen.owed = nil
	return owed
}

func (l *consumerLooks) dropLocked(sessionID string) []relayRecreation {
	owed := l.owedLocked(sessionID)
	if seen := l.seen[sessionID]; seen != nil && !seen.ended.IsZero() {
		delete(l.ran, sessionID)
	}
	delete(l.seen, sessionID)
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

func (l *consumerLooks) takeOwed(sessionID string) []landedCreate {
	l.mu.Lock()
	defer l.mu.Unlock()
	seen := l.seen[sessionID]
	if seen == nil {
		return nil
	}
	owed := seen.owed
	seen.owed = nil
	return owed
}

func (l *consumerLooks) relayRan(sessionID string, ran relayRan) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.seen[sessionID] == nil {
		return
	}
	if l.ran == nil {
		l.ran = map[string]relayRan{}
	}
	l.ran[sessionID] = ran
}

func (l *consumerLooks) relayEnds(sessionID string) (ran relayRan, owed []relayRecreation) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.ran[sessionID], l.owedLocked(sessionID)
}
