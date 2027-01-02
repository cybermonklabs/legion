package main

import (
	"log/slog"
	"maps"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/rolelease"
)

func (s *roleSides) groupOf(role string) roles.Group {
	if s == nil || role == "" {
		return roles.Group{}
	}
	key, _, why := s.now().keyOf(role)
	if why != "" || key.none {
		return roles.Group{}
	}
	return key.group
}

func (s *roleSides) place(role string) rolelease.Place { return s.groupOf(role).Place }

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

const roleOrderGrace = 10 * time.Second

type roleLine struct {
	session, role string
	service       bool
}

type waitingRoleMail struct {
	mu    sync.Mutex
	lines map[roleLine]map[uint64]waitingMessage
}

type waitingMessage struct {
	until time.Time
	tries uint64
}

func (w *waitingRoleMail) tries(line roleLine, sequence uint64) uint64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.lines[line][sequence].tries
}

func (w *waitingRoleMail) waits(line roleLine, sequence uint64, until time.Time, tries uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.lines == nil {
		w.lines = map[roleLine]map[uint64]waitingMessage{}
	}
	if w.lines[line] == nil {
		w.lines[line] = map[uint64]waitingMessage{}
	}
	w.lines[line][sequence] = waitingMessage{until: until, tries: tries}
}

func (w *waitingRoleMail) left(line roleLine, sequence uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.lines[line], sequence)
	if len(w.lines[line]) == 0 {
		delete(w.lines, line)
	}
}

func (w *waitingRoleMail) behind(line roleLine, sequence uint64, now time.Time) (until time.Time, waits bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	maps.DeleteFunc(w.lines[line], func(_ uint64, one waitingMessage) bool { return now.After(one.until.Add(roleOrderGrace)) })
	for earlier, back := range w.lines[line] {
		if earlier < sequence {
			waits = true
			if back.until.After(until) {
				until = back.until
			}
		}
	}
	return until, waits
}
