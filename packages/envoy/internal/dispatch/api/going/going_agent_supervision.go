package going

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
)

func (a *AgentListener) hello(ctx context.Context, req agentwire.HelloRequest) (agentwire.HelloAnswer, *apirefusal.AgentRefusal) {
	if req.Instance == "" {
		return agentwire.HelloAnswer{}, GoingAgentRefusal(apicode.AgentBadRequest, "a hello names its instance")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.instance == req.Instance || a.instance == "" {
		a.instance = req.Instance
		return agentwire.HelloAnswer{}, nil
	}
	freed, _, err := goingrun.ReleaseInstance(a.storeContext(ctx), a.S.Deps.Store.Pool, a.instance, false)
	if err != nil {
		return agentwire.HelloAnswer{}, Of(a.S).GoingAgentFailed(agentwire.CallHello, err)
	}
	a.instance = req.Instance
	if freed != 0 {
		a.S.GoingRunEvents.Wake()
	}
	return agentwire.HelloAnswer{Freed: freed}, nil
}

func (a *AgentListener) renew(ctx context.Context, req agentwire.RenewRequest) (agentwire.RenewAnswer, *apirefusal.AgentRefusal) {
	answer := agentwire.RenewAnswer{Renewed: []agentwire.RenewedLease{}, Stopped: []string{}, Lost: []string{}}
	if req.Instance == "" {
		return answer, GoingAgentRefusal(apicode.AgentBadRequest, "a renew names its instance")
	}
	a.renewed.Store(time.Now().UnixNano())
	a.health.Store(&req.Health)
	for _, given := range req.Given {
		if goingRunID(given.Run, given.LeaseToken) != nil {
			continue
		}
		if err := goingrun.GiveUp(ctx, a.S.Deps.Store.Pool, given.Run, req.Instance, given.LeaseToken); err != nil {
			return answer, Of(a.S).GoingAgentFailed(agentwire.CallRenew, err)
		}
		a.leases.drop(given.Run, given.LeaseToken)
	}
	if len(req.Given) != 0 {
		a.S.GoingRunEvents.Wake()
	}
	for _, named := range req.Leases {
		if goingRunID(named.Run, named.LeaseToken) != nil {
			answer.Lost = append(answer.Lost, named.Run)
			continue
		}
		until, err := goingrun.Renew(ctx, a.S.Deps.Store.Pool, named.Run, req.Instance, named.LeaseToken)
		if err == nil {
			answer.Renewed = append(answer.Renewed, agentwire.RenewedLease{Run: named.Run, EndsAt: until})
			continue
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return answer, Of(a.S).GoingAgentFailed(agentwire.CallRenew, err)
		}
		stopped, err := a.goingRunStopped(ctx, named.Run)
		if err != nil {
			return answer, Of(a.S).GoingAgentFailed(agentwire.CallRenew, err)
		}
		a.leases.drop(named.Run, named.LeaseToken)
		if stopped {
			answer.Stopped = append(answer.Stopped, named.Run)
		} else {
			answer.Lost = append(answer.Lost, named.Run)
		}
	}
	answer.Refused = a.refusedLeases(req.Leases)
	if len(answer.Stopped) != 0 || len(answer.Lost) != 0 || len(answer.Refused) != 0 || len(req.Given) != 0 {
		return answer, nil
	}
	wait := time.NewTimer(goingRenewWait)
	defer wait.Stop()
	for {
		woken, done := a.S.GoingRunEvents.Wait("")
		kept := answer.Renewed[:0]
		for _, lease := range answer.Renewed {
			stopped, err := a.goingRunStopped(ctx, lease.Run)
			if err != nil {
				done()
				return answer, Of(a.S).GoingAgentFailed(agentwire.CallRenew, err)
			}
			if stopped {
				answer.Stopped = append(answer.Stopped, lease.Run)
			} else {
				kept = append(kept, lease)
			}
		}
		answer.Renewed = kept
		answer.Refused = a.refusedLeases(req.Leases)
		if len(answer.Stopped) != 0 || len(answer.Refused) != 0 {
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
	err := a.S.Deps.Store.Pool.QueryRow(ctx, `select exists (select 1 from going_runs where id = $1::uuid and state = 'stopped')`, run).Scan(&stopped)
	return stopped, err
}

func (a *AgentListener) refusedLeases(leases []agentwire.Lease) []agentwire.RefusedRun {
	named := make(map[string]string, len(leases))
	for _, lease := range leases {
		named[lease.Run] = lease.LeaseToken
	}
	return a.leases.refusals(named)
}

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
	a.S.GoingRunEvents.Notify("")
}

func (a *AgentListener) AgentExited(ctx context.Context, stopping bool) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.health.Store(nil)
	a.renewed.Store(0)
	a.leases.dropAll()
	if a.instance == "" {
		return false, nil
	}
	freed, alone, err := goingrun.ReleaseInstance(a.storeContext(ctx), a.S.Deps.Store.Pool, a.instance, !stopping)
	if err == nil {
		a.instance = ""
	}
	if freed != 0 {
		a.S.GoingRunEvents.Wake()
	}
	return !stopping && alone, err
}
