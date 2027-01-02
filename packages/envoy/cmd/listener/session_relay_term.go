package main

import (
	"context"
	"log/slog"
	"time"
)

type relayTerm struct {
	ctx context.Context
}

func (m *sessionRelays) setOwned(term *relayTerm) {
	m.follow(term)
}

func (m *sessionRelays) clearOwned(handedOver func() time.Duration) {
	m.follow(nil)
}

func (m *sessionRelays) follow(term *relayTerm) {
	if m == nil {
		return
	}
	owned := term != nil
	m.eventsMu.Lock()
	if owned && !m.owned.Load() {
		if evidence := m.bindings.evidence(); evidence == nil || evidence.branch() != bindBranchSame {
			m.looks.forgetAll()
		}
	}
	m.term = term
	m.framesMu.Lock()
	changed := m.owned.Swap(owned) != owned
	if changed && !owned {
		m.receiptBinding++
		m.proofs = nil
	}
	m.framesMu.Unlock()
	if !changed {
		m.eventsMu.Unlock()
		return
	}
	if owned {
		m.sweep.termGained()
	} else {
		m.delivery.registrations.clear()
		m.sweep.termLost()
	}
	m.ownershipChanged = true
	if !owned {
		m.ownershipLost = true
	} else {
		m.ownedBind = m.bindings.evidence()
	}
	m.eventsMu.Unlock()
	m.logger.Info("session relays follow the receive-term election", slog.Bool("relaying", owned))
	m.signal()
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
