package supervisetest

import (
	"context"
	"sync"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Attempts is supervise.Store's durable relaunch-attempt ledger in memory. It is storage alone:
// every rule is supervise's (BeginAttempt, RelaunchAttempt's Dispatch, Record, Hold and Settle,
// ApplyClaimWrite). Claim reads the fake's stored claim; Put, Deliver and Retire write it raw and
// must not call Written. A fake passes each ordinary claim write through Written before storing it.
type Attempts struct {
	Claim   func(claim.Token) (supervise.Claim, bool)
	Put     func(supervise.Claim) error
	Deliver func(claim.Token, supervise.Delivery) error
	Retire  func(claim.Token, string) error

	mu   sync.Mutex
	held map[claim.Token]supervise.RelaunchAttempt
}

func (a *Attempts) heldLocked(token claim.Token) *supervise.RelaunchAttempt {
	held, ok := a.held[token]
	if !ok {
		return nil
	}
	held = held.Clone()
	return &held
}

func (a *Attempts) keepLocked(next supervise.RelaunchAttempt) {
	if a.held == nil {
		a.held = map[claim.Token]supervise.RelaunchAttempt{}
	}
	a.held[next.Claim] = next.Clone()
}

// Written is c as the store keeps it after the claim funnel's attempt rule: with its stored
// attempt and no fence.
func (a *Attempts) Written(c supervise.Claim) (supervise.Claim, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	next, err := supervise.ApplyClaimWrite(a.heldLocked(c.Token), c, false)
	if err != nil {
		return c, err
	}
	if next != nil {
		a.keepLocked(*next)
	}
	c.RelaunchAttempt, c.ContinuedFence = next, nil
	return c, nil
}

func (a *Attempts) answerLocked(token claim.Token, disposition supervise.AttemptDisposition) supervise.AttemptWrite {
	w := supervise.AttemptWrite{Disposition: disposition}
	held := a.heldLocked(token)
	if held != nil {
		w.Attempt = *held
	}
	if c, found := a.Claim(token); found {
		c.RelaunchAttempt = held
		w.Claim = &c
	}
	return w
}

// ReadRelaunchAttempt is supervise.Store.ReadRelaunchAttempt.
func (a *Attempts) ReadRelaunchAttempt(_ context.Context, token claim.Token) (supervise.RelaunchAttempt, bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if held := a.heldLocked(token); held != nil {
		return *held, true, nil
	}
	return supervise.RelaunchAttempt{}, false, nil
}

// BeginRelaunchAttempt is supervise.Store.BeginRelaunchAttempt.
func (a *Attempts) BeginRelaunchAttempt(_ context.Context, expected supervise.Claim, next supervise.RelaunchAttempt) (supervise.AttemptWrite, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	stored, found := a.Claim(expected.Token)
	if !found {
		return supervise.AttemptWrite{Disposition: supervise.AttemptMissing}, nil
	}
	begun, disposition, err := supervise.BeginAttempt(a.heldLocked(expected.Token), stored, next)
	if err != nil {
		return supervise.AttemptWrite{}, err
	}
	if disposition == supervise.AttemptApplied {
		a.keepLocked(begun)
	}
	return a.answerLocked(expected.Token, disposition), nil
}

func (a *Attempts) mutate(token claim.Token, id string,
	change func(supervise.Claim, supervise.RelaunchAttempt) (supervise.RelaunchAttempt, *supervise.SettledWrite, supervise.AttemptDisposition, error)) (supervise.AttemptWrite, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	stored, found := a.Claim(token)
	held := a.heldLocked(token)
	switch {
	case !found || held == nil:
		return supervise.AttemptWrite{Disposition: supervise.AttemptMissing}, nil
	case held.ID != id:
		return a.answerLocked(token, supervise.AttemptSuperseded), nil
	}
	next, write, disposition, err := change(stored, *held)
	if err != nil {
		return supervise.AttemptWrite{}, err
	}
	if disposition != supervise.AttemptApplied {
		return a.answerLocked(token, disposition), nil
	}
	if write != nil {
		if write.Delivery != nil && a.Deliver != nil {
			if err := a.Deliver(token, *write.Delivery); err != nil {
				return supervise.AttemptWrite{}, err
			}
		}
		if write.RetireDelivery != "" && a.Retire != nil {
			if err := a.Retire(token, write.RetireDelivery); err != nil {
				return supervise.AttemptWrite{}, err
			}
		}
		write.Claim.ContinuedFence = nil
		if err := a.Put(write.Claim); err != nil {
			return supervise.AttemptWrite{}, err
		}
	}
	a.keepLocked(next)
	return a.answerLocked(token, disposition), nil
}

func attemptOnly(next supervise.RelaunchAttempt, disposition supervise.AttemptDisposition, err error) (supervise.RelaunchAttempt, *supervise.SettledWrite, supervise.AttemptDisposition, error) {
	return next, nil, disposition, err
}

// DispatchRelaunchAttempt is supervise.Store.DispatchRelaunchAttempt.
func (a *Attempts) DispatchRelaunchAttempt(_ context.Context, token claim.Token, id, nonce string, plan runtime.RelaunchStopPlan) (supervise.AttemptWrite, error) {
	return a.mutate(token, id, func(_ supervise.Claim, held supervise.RelaunchAttempt) (supervise.RelaunchAttempt, *supervise.SettledWrite, supervise.AttemptDisposition, error) {
		return attemptOnly(held.Dispatch(nonce, plan))
	})
}

// RecordRelaunchEvidence is supervise.Store.RecordRelaunchEvidence.
func (a *Attempts) RecordRelaunchEvidence(_ context.Context, token claim.Token, id string, observation runtime.Observation) (supervise.AttemptWrite, error) {
	return a.mutate(token, id, func(_ supervise.Claim, held supervise.RelaunchAttempt) (supervise.RelaunchAttempt, *supervise.SettledWrite, supervise.AttemptDisposition, error) {
		return attemptOnly(held.Record(observation))
	})
}

// HoldRelaunchEnding is supervise.Store.HoldRelaunchEnding.
func (a *Attempts) HoldRelaunchEnding(_ context.Context, token claim.Token, id string, ending supervise.HeldEnding) (supervise.AttemptWrite, error) {
	return a.mutate(token, id, func(_ supervise.Claim, held supervise.RelaunchAttempt) (supervise.RelaunchAttempt, *supervise.SettledWrite, supervise.AttemptDisposition, error) {
		return attemptOnly(held.Hold(ending))
	})
}

// SettleRelaunchAttempt is supervise.Store.SettleRelaunchAttempt.
func (a *Attempts) SettleRelaunchAttempt(_ context.Context, token claim.Token, id string, settlement supervise.RelaunchSettlement) (supervise.AttemptWrite, error) {
	return a.mutate(token, id, func(stored supervise.Claim, held supervise.RelaunchAttempt) (supervise.RelaunchAttempt, *supervise.SettledWrite, supervise.AttemptDisposition, error) {
		return held.Settle(stored, settlement)
	})
}
