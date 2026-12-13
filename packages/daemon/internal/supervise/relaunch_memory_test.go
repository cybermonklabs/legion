package supervise

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// The memStore's durable relaunch ledger is storage alone, as supervisetest.Attempts is (this
// package's tests cannot import supervisetest, which imports this package): every rule is
// BeginAttempt's, RelaunchAttempt's Dispatch, Record, Hold and Settle, and ApplyClaimWrite.

func (s *memStore) ReadRelaunchAttempt(_ context.Context, token claim.Token) (RelaunchAttempt, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.failures["ReadRelaunchAttempt"]; err != nil {
		return RelaunchAttempt{}, false, err
	}
	if a := s.claims[token].RelaunchAttempt; a != nil {
		return a.Clone(), true, nil
	}
	return RelaunchAttempt{}, false, nil
}

func (s *memStore) attemptAnswerLocked(token claim.Token, disposition AttemptDisposition) AttemptWrite {
	c := s.loadLocked(token)
	w := AttemptWrite{Disposition: disposition, Claim: &c}
	if c.RelaunchAttempt != nil {
		w.Attempt = c.RelaunchAttempt.Clone()
	}
	return w
}

func (s *memStore) BeginRelaunchAttempt(_ context.Context, expected Claim, a RelaunchAttempt) (AttemptWrite, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.failures["BeginRelaunchAttempt"]; err != nil {
		return AttemptWrite{}, err
	}
	c, found := s.claims[expected.Token]
	if !found {
		return AttemptWrite{Disposition: AttemptMissing}, nil
	}
	next, disposition, err := BeginAttempt(c.RelaunchAttempt, s.loadLocked(c.Token), a)
	if err != nil {
		return AttemptWrite{}, err
	}
	if disposition == AttemptApplied {
		c.RelaunchAttempt = &next
		s.claims[c.Token] = c
	}
	return s.attemptAnswerLocked(c.Token, disposition), nil
}

func (s *memStore) mutateAttempt(token claim.Token, id, method string,
	change func(Claim, RelaunchAttempt) (RelaunchAttempt, *SettledWrite, AttemptDisposition, error)) (AttemptWrite, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.failures[method]; err != nil {
		return AttemptWrite{}, err
	}
	c, found := s.claims[token]
	switch {
	case !found || c.RelaunchAttempt == nil:
		return AttemptWrite{Disposition: AttemptMissing}, nil
	case c.RelaunchAttempt.ID != id:
		return s.attemptAnswerLocked(token, AttemptSuperseded), nil
	}
	next, write, disposition, err := change(s.loadLocked(token), c.RelaunchAttempt.Clone())
	if err != nil {
		return AttemptWrite{}, err
	}
	if disposition != AttemptApplied {
		return s.attemptAnswerLocked(token, disposition), nil
	}
	if write == nil {
		c.RelaunchAttempt = &next
		s.claims[token] = c
		return s.attemptAnswerLocked(token, disposition), nil
	}
	if write.Delivery != nil {
		if err := s.failures["PutDelivery"]; err != nil {
			return AttemptWrite{}, err
		}
	}
	if write.RetireDelivery != "" {
		if err := s.failures["RetireDelivery"]; err != nil {
			return AttemptWrite{}, err
		}
		if d, ok := s.deliveries[token]; !ok || d.ID != write.RetireDelivery {
			return AttemptWrite{}, ErrOtherDelivery
		}
	}
	settled := write.Claim
	settled.RelaunchAttempt = &next
	if err := s.putClaimLocked(settled, true); err != nil {
		return AttemptWrite{}, err
	}
	if write.Delivery != nil {
		s.deliveries[token] = *write.Delivery
	}
	if write.RetireDelivery != "" {
		delete(s.deliveries, token)
	}
	return s.attemptAnswerLocked(token, disposition), nil
}

func attemptOnly(next RelaunchAttempt, disposition AttemptDisposition, err error) (RelaunchAttempt, *SettledWrite, AttemptDisposition, error) {
	return next, nil, disposition, err
}

func (s *memStore) DispatchRelaunchAttempt(_ context.Context, token claim.Token, id, nonce string, plan runtime.RelaunchStopPlan) (AttemptWrite, error) {
	return s.mutateAttempt(token, id, "DispatchRelaunchAttempt", func(_ Claim, a RelaunchAttempt) (RelaunchAttempt, *SettledWrite, AttemptDisposition, error) {
		return attemptOnly(a.Dispatch(nonce, plan))
	})
}

func (s *memStore) RecordRelaunchEvidence(_ context.Context, token claim.Token, id string, observation runtime.Observation) (AttemptWrite, error) {
	return s.mutateAttempt(token, id, "RecordRelaunchEvidence", func(_ Claim, a RelaunchAttempt) (RelaunchAttempt, *SettledWrite, AttemptDisposition, error) {
		return attemptOnly(a.Record(observation))
	})
}

func (s *memStore) HoldRelaunchEnding(_ context.Context, token claim.Token, id string, ending HeldEnding) (AttemptWrite, error) {
	return s.mutateAttempt(token, id, "HoldRelaunchEnding", func(_ Claim, a RelaunchAttempt) (RelaunchAttempt, *SettledWrite, AttemptDisposition, error) {
		return attemptOnly(a.Hold(ending))
	})
}

func (s *memStore) SettleRelaunchAttempt(_ context.Context, token claim.Token, id string, settlement RelaunchSettlement) (AttemptWrite, error) {
	return s.mutateAttempt(token, id, "SettleRelaunchAttempt", func(stored Claim, a RelaunchAttempt) (RelaunchAttempt, *SettledWrite, AttemptDisposition, error) {
		return a.Settle(stored, settlement)
	})
}
