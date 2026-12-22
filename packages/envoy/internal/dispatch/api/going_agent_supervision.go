package api

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
)

func (a *AgentListener) hello(ctx context.Context, req agentwire.HelloRequest) (agentwire.HelloAnswer, *agentwire.Error) {
	if req.Instance == "" {
		return agentwire.HelloAnswer{}, goingAgentRefusal(agentwire.CodeBadRequest, "a hello names its instance")
	}
	if a.private != nil {
		// Another worker's hello does not revoke a live lease. A takeover is decided by the store.
		return agentwire.HelloAnswer{}, nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.instance == req.Instance || a.instance == "" {
		a.instance = req.Instance
		return agentwire.HelloAnswer{}, nil
	}
	freed, _, err := goingrun.ReleaseInstance(a.storeContext(ctx), a.s.deps.Store.Pool, a.instance, false)
	if err != nil {
		return agentwire.HelloAnswer{}, goingAgentFailed(agentwire.CallHello, err)
	}
	a.instance = req.Instance
	if freed != 0 {
		a.s.goingRunEvents.Wake()
	}
	return agentwire.HelloAnswer{Freed: freed}, nil
}

func (a *AgentListener) renew(ctx context.Context, req agentwire.RenewRequest) (agentwire.RenewAnswer, *agentwire.Error) {
	answer := agentwire.RenewAnswer{Renewed: []agentwire.RenewedLease{}, Stopped: []string{}, Lost: []string{}}
	if req.Instance == "" {
		return answer, goingAgentRefusal(agentwire.CodeBadRequest, "a renew names its instance")
	}
	if a.private != nil && len(req.Leases) == 0 {
		return answer, goingAgentRefusal(agentwire.CodeBadRequest, "a private renewal needs a run lease")
	}
	a.renewed.Store(time.Now().UnixNano())
	a.health.Store(&req.Health)
	for _, named := range req.Leases {
		if goingRunID(named.Run, named.LeaseToken) != nil {
			answer.Lost = append(answer.Lost, named.Run)
			continue
		}
		if a.private != nil {
			_, refusal := a.authorizeCall(ctx, agentwire.CallRequest{Run: named.Run, LeaseToken: named.LeaseToken})
			if refusal != nil {
				answer.Lost = append(answer.Lost, named.Run)
				continue
			}
		}
		until, err := goingrun.Renew(ctx, a.s.deps.Store.Pool, named.Run, req.Instance, named.LeaseToken)
		if err == nil {
			answer.Renewed = append(answer.Renewed, agentwire.RenewedLease{Run: named.Run, EndsAt: until})
			continue
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return answer, goingAgentFailed(agentwire.CallRenew, err)
		}
		if a.private != nil {
			// Only an already renewed lease may observe Stop. Stop can race the update.
			answer.Lost = append(answer.Lost, named.Run)
			continue
		}
		stopped, err := a.goingRunStopped(ctx, named.Run)
		if err != nil {
			return answer, goingAgentFailed(agentwire.CallRenew, err)
		}
		if stopped {
			answer.Stopped = append(answer.Stopped, named.Run)
		} else {
			answer.Lost = append(answer.Lost, named.Run)
		}
	}
	if len(answer.Stopped) != 0 || len(answer.Lost) != 0 {
		return answer, nil
	}
	waitFor := goingRenewWait
	if a.private != nil {
		waitFor = agentwire.PrivateRenewWait
	}
	wait := time.NewTimer(waitFor)
	defer wait.Stop()
	for {
		woken, done := a.s.goingRunEvents.wait("")
		kept := answer.Renewed[:0]
		for _, lease := range answer.Renewed {
			stopped, err := a.goingRunStopped(ctx, lease.Run)
			if err != nil {
				done()
				return answer, goingAgentFailed(agentwire.CallRenew, err)
			}
			if stopped {
				answer.Stopped = append(answer.Stopped, lease.Run)
			} else {
				kept = append(kept, lease)
			}
		}
		answer.Renewed = kept
		if len(answer.Stopped) != 0 {
			done()
			return answer, nil
		}
		select {
		case <-woken:
			done()
		case <-wait.C:
			done()
			return answer, nil
		case <-ctx.Done():
			done()
			return answer, nil
		}
	}
}

func (a *AgentListener) goingRunStopped(ctx context.Context, run string) (bool, error) {
	var stopped bool
	err := a.s.deps.Store.Pool.QueryRow(ctx, `select exists (select 1 from going_runs where id = $1::uuid and state = 'stopped')`, run).Scan(&stopped)
	return stopped, err
}

// LastRenewal is zero until this listener receives a renew.
func (a *AgentListener) LastRenewal() time.Time {
	if nanos := a.renewed.Load(); nanos != 0 {
		return time.Unix(0, nanos)
	}
	return time.Time{}
}

func (a *AgentListener) Health() (agentwire.Health, bool) {
	if health := a.health.Load(); health != nil {
		return *health, true
	}
	return agentwire.Health{}, false
}

func (a *AgentListener) SetRunSlots(slots int) {
	a.leaseSlots.Store(int64(slots))
	a.s.goingRunEvents.Notify("")
}

// AgentExited releases this listener's worker leases; it reports whether the worker died
// while holding one run, so the supervisor can distinguish that from a shared resource fault.
func (a *AgentListener) AgentExited(ctx context.Context, stopping bool) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.health.Store(nil)
	a.renewed.Store(0)
	if a.instance == "" {
		return false, nil
	}
	freed, alone, err := goingrun.ReleaseInstance(a.storeContext(ctx), a.s.deps.Store.Pool, a.instance, !stopping)
	if err == nil {
		a.instance = ""
	}
	if freed != 0 {
		a.s.goingRunEvents.Wake()
	}
	return !stopping && alone, err
}
