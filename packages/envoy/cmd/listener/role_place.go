package main

import (
	"log/slog"
	"maps"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/rolelease"
)

func (s *roleSides) place(role string) rolelease.Place {
	if s == nil || role == "" {
		return rolelease.Place{}
	}
	key, _, why := s.now().keyOf(role)
	if why != "" || key.none {
		return rolelease.Place{}
	}
	return key.group.Place
}

func (s *roleSides) everMoved(role string) bool { return s.place(role).Number != 0 }

func (s *roleSides) carriedOver(role string, sequence uint64, at time.Time, msgID string) bool {
	return s.place(role).Done(sequence, at, msgID)
}

func (s *roleSides) passesOver(role string, stored bus.StoredMessage) bool {
	return s.carriedOver(role, stored.Sequence, stored.Time, stored.MsgID)
}

func (s *roleSides) since(role string, sequence uint64) bool {
	return sequence == 0 || sequence > s.place(role).Number
}

func (m *sessionRelays) passOver(sessionID, streamID string, msg bus.SessionMessage, attrs ...slog.Attr) roleFrameResult {
	if !m.settleWithheld(sessionID, streamID, msg) {
		return roleFrameResult{handled: true}
	}
	if err := msg.Ack(); err != nil {
		m.logger.LogEvent(slog.LevelWarn, relayUnacknowledgedLine, append(attrs, slog.String("error", err.Error()))...)
		return roleFrameResult{handled: true}
	}
	m.takenElsewhere(sessionID, streamID, msg.StreamSeq)
	return roleFrameResult{handled: true, ended: true}
}

// roleOrderGrace is how long a later message waits past the moment at which the server sends the earlier one again. An
// earlier one that is gone from the log stops its role no longer than that.
const roleOrderGrace = 10 * time.Second

type roleLine struct{ session, role string }

type waitingRoleMail struct {
	mu    sync.Mutex
	lines map[roleLine]map[uint64]time.Time
}

func (w *waitingRoleMail) waits(line roleLine, sequence uint64, until time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.lines == nil {
		w.lines = map[roleLine]map[uint64]time.Time{}
	}
	if w.lines[line] == nil {
		w.lines[line] = map[uint64]time.Time{}
	}
	w.lines[line][sequence] = until.Add(roleOrderGrace)
}

func (w *waitingRoleMail) left(line roleLine, sequence uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.lines[line], sequence)
	if len(w.lines[line]) == 0 {
		delete(w.lines, line)
	}
}

func (w *waitingRoleMail) behind(line roleLine, sequence uint64, now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	maps.DeleteFunc(w.lines[line], func(_ uint64, until time.Time) bool { return now.After(until) })
	for earlier := range w.lines[line] {
		if earlier < sequence {
			return true
		}
	}
	return false
}
