package driver

import (
	"context"
	"errors"
	"slices"
	"time"

	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

const turnSecondsLimit = "turn_seconds"

var errTurnDeadline = errors.New("the turn used its time limit")

// The lease remains live past the deadline so the driver can record and finish cancellation.
func (s *session) syncTurnDeadline() {
	var deadline time.Time
	if s.facts.open && s.state.Phase == core.Running && s.state.Cancel == core.CancelNone {
		deadline = s.facts.turn.Deadline
	}
	if deadline.Equal(s.turnDeadline) {
		return
	}
	s.clearTurnDeadline()
	if !deadline.IsZero() {
		s.turnDeadline = deadline
		s.turnWork, s.turnCancel = s.d.cfg.Clock.WithDeadlineCause(s.ctx(), deadline, errTurnDeadline)
	}
}

func (s *session) clearTurnDeadline() {
	if s.turnCancel != nil {
		s.turnCancel()
	}
	s.turnWork, s.turnCancel, s.turnDeadline, s.deadlineQueued = nil, nil, time.Time{}, false
}

func (s *session) workContext() context.Context {
	if s.turnWork != nil {
		return s.turnWork
	}
	return s.ctx()
}

func (s *session) turnDeadlineDone() <-chan struct{} {
	if s.turnWork == nil || s.deadlineQueued {
		return nil
	}
	return s.turnWork.Done()
}

func (s *session) turnExpired() bool {
	t := s.facts.turn
	return s.facts.open && !t.Deadline.IsZero() && !s.d.cfg.Clock.Now().Before(t.Deadline)
}

// Check the time at the effect boundary too: a notice or model completion can win
// the select even when the deadline is ready.
func (s *session) stopAtTurnDeadline() bool {
	if s.state.Phase != core.Running || s.state.Cancel != core.CancelNone || !s.turnExpired() {
		return false
	}
	if !s.deadlineQueued && !slices.ContainsFunc(s.queue, func(e core.Effect) bool {
		a, ok := e.(core.ApplyCancel)
		return ok && a.Turn == s.state.Turn
	}) {
		s.deadlineQueued = true
		if s.model != nil {
			s.model.stop()
		}
		s.queue = slices.Insert(s.queue, 0, s.apply(core.LimitReached{Turn: s.state.Turn})...)
	}
	return true
}

func lowerOutputLimit(current, definition int) int {
	if definition > 0 && (current == 0 || definition < current) {
		return definition
	}
	return current
}
