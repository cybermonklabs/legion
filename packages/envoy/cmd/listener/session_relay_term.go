package main

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
)

type relayTerm struct {
	ctx        context.Context
	untilLoss  func() time.Duration
	handedOver func() time.Duration
	expired    bool
}

func (t *relayTerm) handOverLeft() time.Duration {
	switch {
	case t == nil:
		return 0
	case t.handedOver != nil:
		return t.handedOver()
	case t.untilLoss != nil:
		return t.untilLoss()
	case t.ctx.Err() != nil:
		return 0
	}
	return math.MaxInt64
}

type relayFence struct {
	ctx     context.Context
	end     context.CancelFunc
	term    *relayTerm
	unwatch func() bool
}

func (m *sessionRelays) setOwned(term *relayTerm) {
	if m == nil {
		return
	}
	m.eventsMu.Lock()
	if term.ctx.Err() != nil {
		m.eventsMu.Unlock()
		return
	}
	changed := m.followLocked(term)
	m.eventsMu.Unlock()
	if changed {
		m.ownershipMoved(true)
	}
}

func (m *sessionRelays) clearOwned(handedOver func() time.Duration) {
	if m == nil {
		return
	}
	m.eventsMu.Lock()
	switch {
	case m.term != nil && handedOver != nil && m.term.ctx.Err() == nil:
		cleared := *m.term
		cleared.handedOver = handedOver
		m.cleared = &cleared
	case m.term != nil:
		m.cleared = m.term
	}
	changed := m.followLocked(nil)
	m.eventsMu.Unlock()
	if changed {
		m.ownershipMoved(false)
	}
}

func (m *sessionRelays) followLocked(term *relayTerm) bool {
	m.term = term
	m.fenceLocked(term)
	owned := term != nil
	if owned && !m.owned.Load() {
		if evidence := m.bindings.evidence(); evidence == nil || evidence.branch() != bindBranchSame {
			m.looks.forgetAll()
		}
	}
	m.framesMu.Lock()
	changed := m.owned.Swap(owned) != owned
	if changed && !owned {
		m.receiptBinding++
		m.proofs = nil
	}
	m.framesMu.Unlock()
	if !changed {
		return false
	}
	m.ownershipChanged = true
	if owned {
		m.sweep.termGained()
		m.ownedBind, m.ownedExpired = m.bindings.evidence(), term.expired
	} else {
		m.delivery.registrations.clear()
		m.sweep.termLost()
		m.ownershipLost = true
		m.ownedBind, m.ownedExpired = nil, false
	}
	return true
}

func (m *sessionRelays) ownershipMoved(owned bool) {
	m.logger.Info("session relays follow the receive-term election", slog.Bool("relaying", owned))
	m.signal()
}

func (m *sessionRelays) fenceLocked(term *relayTerm) {
	f := m.fence
	if f != nil && f.unwatch != nil {
		f.unwatch()
		f.unwatch = nil
	}
	switch {
	case term == nil:
		if f != nil {
			f.end()
		}
		m.fence = nil
	case f == nil || f.ctx.Err() != nil:
		if f != nil {
			f.end()
		}
		ctx, end := context.WithCancel(term.ctx)
		m.fence = &relayFence{ctx: ctx, end: end, term: term}
	default:
		f.term = term
		f.unwatch = context.AfterFunc(term.ctx, f.end)
	}
}

type termFence func(context.Context) (context.Context, context.CancelFunc, bool)

func (f termFence) hold(ctx context.Context) (context.Context, context.CancelFunc, bool) {
	if f == nil {
		return ctx, func() {}, true
	}
	return f(ctx)
}

func cutByTerm(err error, termCtx, parent context.Context) bool {
	return err != nil && termCtx.Err() != nil && parent.Err() == nil
}

func (m *sessionRelays) termContext(ctx context.Context) (context.Context, context.CancelFunc, bool) {
	term, fence, left := m.fencedTerm()
	if left <= 0 {
		return nil, nil, false
	}
	var bounded context.Context
	var cancel context.CancelFunc
	if term.untilLoss == nil {
		bounded, cancel = context.WithCancel(ctx)
	} else {
		bounded, cancel = context.WithTimeout(ctx, left)
	}
	unwatch := context.AfterFunc(fence, cancel)
	return bounded, func() {
		unwatch()
		cancel()
	}, true
}

func (m *sessionRelays) currentTerm() (*relayTerm, time.Duration) {
	term, _, left := m.fencedTerm()
	return term, left
}

func (m *sessionRelays) fencedTerm() (*relayTerm, context.Context, time.Duration) {
	m.eventsMu.Lock()
	term := m.term
	var follows context.Context
	if term != nil {
		follows = term.ctx
		if f := m.fence; f != nil && f.term == term {
			follows = f.ctx
		}
	}
	m.eventsMu.Unlock()
	if term == nil || term.ctx.Err() != nil || follows.Err() != nil {
		return nil, nil, 0
	}
	if term.untilLoss == nil {
		return term, follows, math.MaxInt64
	}
	return term, follows, term.untilLoss()
}

func (m *sessionRelays) pullBound() time.Duration {
	_, left := m.currentTerm()
	return left
}

func (m *sessionRelays) frameBound(fence context.Context) bus.ConsumerBound {
	return func() time.Duration {
		_, current, left := m.fencedTerm()
		if current != fence {
			return 0
		}
		return left
	}
}

type termAcker struct {
	bus.SessionAcker
	bound bus.ConsumerBound
}

func (a termAcker) Ack() error { return a.within(a.SessionAcker.Ack) }

func (a termAcker) InProgress() error { return a.within(a.SessionAcker.InProgress) }

func (a termAcker) NakWithDelay(delay time.Duration) error {
	return a.within(func() error { return a.SessionAcker.NakWithDelay(delay) })
}

func (a termAcker) AckSync() error {
	return a.within(func() error { return ackAnswered(a.SessionAcker) })
}

func (a termAcker) holds() bool {
	return a.bound == nil || a.bound() > 0
}

func (a termAcker) within(answer func() error) error {
	if !a.holds() {
		return bus.ErrSessionConsumerBound
	}
	return answer()
}

func (m *sessionRelays) handOverLeft() time.Duration {
	m.eventsMu.Lock()
	term := m.term
	if term == nil {
		term = m.cleared
	}
	m.eventsMu.Unlock()
	return term.handOverLeft()
}

func (m *sessionRelays) giveBackLeft() time.Duration {
	if m.beforeGiveBack != nil {
		m.beforeGiveBack()
	}
	return m.handOverLeft()
}

func (m *sessionRelays) confirmGiveBack() error {
	left := m.handOverLeft()
	if left <= 0 {
		return fmt.Errorf("%w: its hand-over bound ran out before the server confirmed its naks", bus.ErrSessionConsumerBound)
	}
	ctx, cancel := context.WithTimeout(m.handOverCtx, min(left, m.replyReadWait))
	defer cancel()
	err := m.delivery.consumers.Flush(ctx)
	if err != nil && m.handOverLeft() <= 0 {
		return fmt.Errorf("%w: its hand-over bound ran out before the server confirmed its naks: %w", bus.ErrSessionConsumerBound, err)
	}
	return err
}

func (m *sessionRelays) pastTerm(ctx context.Context, sessionID string, pull *bus.SessionPull) relayOutcome {
	m.logger.Info("session relay sends nothing more: its pull or a frame's publish found this pod's receive term over, or another pod may hold the machine's lease; it waits for the term's end or a new term",
		slog.String("session_id", sessionID))
	if m.pastTermBegins != nil {
		m.pastTermBegins(sessionID)
	}
	if pull.Connected() {
		_ = pull.Detach(ctx)
	}
	for m.pullBound() <= 0 {
		if clock.Real().Sleep(ctx, relayTermPoll) != nil {
			return relayEnded
		}
	}
	m.logger.Info("session relay starts again at the ack floor with a new pull: the term its pull was held to ended, and this task serves a term again",
		slog.String("session_id", sessionID))
	return relayReconnected
}
