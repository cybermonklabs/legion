package main

import (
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
	found          []time.Time
	made           time.Time
	start          bus.SessionConsumerStart
	began          *bus.SessionConsumerStart
	sent           bool
	relayID, runID string
}

type relayRan struct {
	relayID, runID    string
	lastSeq, boundary uint64
}

type consumerSeen struct {
	created                  time.Time
	none                     bool
	at, revision             uint64
	ended                    time.Time
	began                    *bus.SessionConsumerStart
	sent                     bool
	beganRelayID, beganRunID string
	owed                     []landedCreate
	ran                      relayRan
}

func (s *consumerSeen) settle(created time.Time) {
	s.created, s.none, s.began, s.sent = created, false, nil, false
}

type consumerLooks struct {
	machineID string
	relays    func(sessionID string) (ours bool, why relayCancelReason, revision uint64)
	restarted func(reason string)
	write     func([]relayRecreation)

	mu        sync.Mutex
	keepEnded time.Duration
	seen      map[string]*consumerSeen
}

func (l *consumerLooks) seenLocked(sessionID string, at uint64, compares bool) *consumerSeen {
	if l.relays == nil {
		return nil
	}
	ours, _, revision := l.relays(sessionID)
	if !ours {
		return nil
	}
	seen := l.seen[sessionID]
	if seen == nil || !seen.ended.IsZero() && !compares {
		fresh := &consumerSeen{}
		if seen != nil {
			fresh.owed, fresh.ran = seen.owed, seen.ran
		}
		if l.seen == nil {
			l.seen = map[string]*consumerSeen{}
		}
		l.seen[sessionID], seen = fresh, fresh
	}
	if at < seen.at {
		return nil
	}
	seen.at, seen.revision, seen.ended = at, revision, time.Time{}
	return seen
}

func (l *consumerLooks) deletedLocked(sessionID string, at uint64) *consumerSeen {
	seen := l.seen[sessionID]
	if seen == nil || at < seen.at {
		return nil
	}
	if _, why, _ := l.relays(sessionID); seen.ended.IsZero() && why != relayCancelSessionGone {
		return nil
	}
	seen.at = at
	return seen
}

func (l *consumerLooks) look(sessionID string, look consumerLook) []landedCreate {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var seen *consumerSeen
	if look.by == lookDelete {
		seen = l.deletedLocked(sessionID, look.at)
	} else {
		seen = l.seenLocked(sessionID, look.at, look.by == lookRepairAfterDelete && !look.made.IsZero())
	}
	if seen == nil {
		return nil
	}
	var counted []landedCreate
	finds := func(created time.Time) {
		if !seen.created.Equal(created) && (seen.none || !seen.created.IsZero()) {
			create, reason := seen.recreated(look, created)
			l.restarted(reason)
			counted = append(counted, create)
		}
		seen.settle(created)
	}
	for _, created := range look.found {
		finds(created)
	}
	if look.began != nil {
		seen.begin(look)
	}
	if !look.start.CreatedAt.IsZero() {
		finds(look.start.CreatedAt)
	}
	if look.by == lookRestart {
		return counted
	}
	seen.owed = append(seen.owed, counted...)
	return nil
}

func (s *consumerSeen) begin(look consumerLook) {
	began := *look.began
	if s.began != nil && began.PriorCreated.IsZero() {
		began = replacing(began, *s.began)
	}
	s.began, s.sent = &began, s.sent || look.sent
	s.beganRelayID, s.beganRunID = look.relayID, look.runID
}

func replacing(start, began bus.SessionConsumerStart) bus.SessionConsumerStart {
	start.Redeliver = start.Redeliver || began.Redeliver
	start.PriorCreated, start.PriorSent, start.PriorDelivered = began.PriorCreated, began.PriorSent, began.PriorDelivered
	return start
}

func (s *consumerSeen) recreated(look consumerLook, created time.Time) (landedCreate, string) {
	mine := look.made.Equal(created)
	switch {
	case mine && look.by == lookRestart:
		start := look.start
		if !start.CreatedAt.Equal(created) || !start.Created {
			start = *look.began
			start.CreatedAt = created
		}
		if s.began != nil && start.PriorCreated.IsZero() {
			start = replacing(start, *s.began)
		}
		return landedCreate{start: start, relayID: look.relayID, runID: look.runID, own: true}, restartReason(start)
	case s.began != nil && s.sent && !mine:
		start := *s.began
		start.CreatedAt = created
		return landedCreate{start: start, relayID: s.beganRelayID, runID: s.beganRunID, own: true}, restartReason(start)
	}
	create := landedCreate{start: bus.SessionConsumerStart{CreatedAt: created}}
	if look.start.CreatedAt.Equal(created) {
		create.start.StreamID, create.start.LastSeq = look.start.StreamID, look.start.LastSeq
	}
	if s.began != nil && mine {
		create.relayID, create.runID = s.beganRelayID, s.beganRunID
	}
	switch {
	case mine && look.by != lookRegistration:
		return create, consumerRestartRepair
	case mine && s.began != nil:
		return create, restartReason(*s.began)
	case mine || s.none:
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

func (l *consumerLooks) foundNone(sessionID string, at uint64) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if seen := l.seenLocked(sessionID, at, false); seen != nil {
		created := seen.created
		seen.settle(created)
		seen.none = true
	}
}

func (l *consumerLooks) relayedHere(entry *session.SessionEntry) bool {
	return entry != nil && entry.Delivery == session.DeliveryConsumer && entry.MachineID == l.machineID
}

func (l *consumerLooks) registered(sessionID string, replaced *session.SessionEntry, look *consumerLook) {
	if l == nil {
		return
	}
	if !l.relayedHere(replaced) {
		l.forget(sessionID)
	}
	if look != nil {
		l.look(sessionID, *look)
	}
}

func (l *consumerLooks) changed(change session.Change, now func() time.Time) {
	if l.relayedHere(change.Entry) {
		return
	}
	l.mu.Lock()
	seen := l.seen[change.SessionID]
	if seen == nil || change.Revision < seen.revision {
		l.mu.Unlock()
		return
	}
	if _, why, _ := l.relays(change.SessionID); change.Entry == nil && why != relayCancelBindingLost {
		if seen.ended.IsZero() {
			seen.ended = now()
		}
		l.mu.Unlock()
		return
	}
	owed := l.dropLocked(change.SessionID)
	l.mu.Unlock()
	l.writeOwed(owed)
}

func (l *consumerLooks) dropLocked(sessionID string) []relayRecreation {
	seen := l.seen[sessionID]
	if seen == nil {
		return nil
	}
	delete(l.seen, sessionID)
	owed := make([]relayRecreation, 0, len(seen.owed))
	for _, create := range seen.owed {
		record := relayRecreation{sessionID: sessionID, relayID: create.relayID, runID: create.runID, lastSeq: create.start.LastSeq, boundary: seen.ran.boundary}
		if record.runID == "" {
			record.relayID, record.runID = seen.ran.relayID, seen.ran.runID
		}
		if record.lastSeq == 0 {
			record.lastSeq = seen.ran.lastSeq
		}
		owed = append(owed, record)
	}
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
	if l == nil {
		return
	}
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

func (l *consumerLooks) prune(now time.Time) {
	l.forgetWhere(func(seen *consumerSeen) bool {
		return !seen.ended.IsZero() && now.Sub(seen.ended) >= l.keepEnded
	})
}

func (l *consumerLooks) keepEndedFor(kept time.Duration) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.keepEnded = kept
}

func (l *consumerLooks) remembers(sessionID string) bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.seen[sessionID] != nil
}

func (l *consumerLooks) owe(sessionID string, creates []landedCreate) {
	if l == nil || len(creates) == 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if seen := l.seen[sessionID]; seen != nil {
		seen.owed = append(seen.owed, creates...)
	}
}

func (l *consumerLooks) takeOwed(sessionID string) []landedCreate {
	if l == nil {
		return nil
	}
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
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if seen := l.seen[sessionID]; seen != nil {
		seen.ran = ran
	}
}
