package supervise

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
)

// InfrastructureFailure records a runtime failure separately from the agent's retry budget.
type InfrastructureFailure struct {
	ID          string              `json:"id"`
	Stage       fault.Op            `json:"stage"`
	Boundary    fault.Boundary      `json:"boundary"`
	Class       string              `json:"class"`
	Code        string              `json:"code"`
	Cause       FailureCause        `json:"cause"`
	Detail      string              `json:"detail"`
	At          time.Time           `json:"at"`
	Retry       int                 `json:"retry,omitempty"`
	PendingStop *infrastructureStop `json:"pendingStop,omitempty"`
}

type infrastructureStop struct {
	Locator     runtime.Locator `json:"locator"`
	Generation  uint64          `json:"generation,omitempty"`
	Release     bool            `json:"release,omitempty"`
	Session     string          `json:"session,omitempty"`
	SessionFile string          `json:"sessionFile,omitempty"`
}

func (c Claim) PermanentInfrastructureFailure() *InfrastructureFailure {
	if f := c.InfrastructureFailure; c.State == StateFailed && !c.InfrastructureChanged && f != nil && f.Class == fault.Permanent.String() && f.At.Equal(c.FailedAt) {
		return f
	}
	return nil
}

func (c Claim) hasStopFault() bool {
	f := c.InfrastructureFailure
	return f != nil && f.Stage == fault.StopWorker && (f.Code != fault.UnknownCode || f.PendingStop != nil)
}

// UnconfirmedInfrastructureStop is the process whose failed stop has not been settled.
func (c Claim) UnconfirmedInfrastructureStop() *runtime.Locator {
	f := c.InfrastructureFailure
	if f == nil || f.Stage != fault.StopWorker {
		return nil
	}
	if f.PendingStop != nil {
		return &f.PendingStop.Locator
	}
	if c.State == StateFailed && f.At.Equal(c.FailedAt) && c.ProcessEndedAt().IsZero() {
		return c.Locator
	}
	return nil
}

func (m *Machine) infrastructureFailure(ctx context.Context, stage fault.Op, cause FailureCause, err error) *fault.Error {
	if ctx.Err() != nil {
		return nil
	}
	finding := fault.WorkerRuntime(stage, err)
	if finding == nil && errors.Is(err, runtime.ErrPodFailed) {
		finding = fault.Unknown(fault.KubernetesBoundary, stage, err)
	}
	if finding == nil {
		return nil
	}
	switch finding.Op {
	case fault.RegisterWorker:
		stage, cause = fault.RegisterWorker, CauseNeverRegistered
	case fault.StopWorker:
		stage, cause = fault.StopWorker, CauseStopRefused
	}
	f := &InfrastructureFailure{ID: uuid.NewString(), Stage: stage, Boundary: finding.Boundary, Class: finding.Class.String(),
		Code: finding.Code, Cause: cause, Detail: storetext.FarSideError(finding.Err.Error()), At: m.deps.Clock.Now().Truncate(time.Microsecond)}
	if prev := m.claim.InfrastructureFailure; finding.Class == fault.Transient && prev != nil && prev.Stage == f.Stage && prev.Code == f.Code {
		f.Retry = prev.Retry
		if fault.Backoff(f.Retry) < fault.BackoffMost {
			f.Retry++
		}
	}
	m.claim.InfrastructureFailure, m.claim.InfrastructureChanged = f, true
	if stage != fault.StopWorker {
		m.claim.LastStartFailure = storetext.FarSideError(fmt.Sprintf("%s: %s", finding.Label(), f.Detail))
		m.claim.LastStartFailureAt = f.At
	}
	m.log.Warn("supervise: infrastructure failed without charging the agent", "stage", f.Stage, "boundary", f.Boundary,
		"class", f.Class, "code", f.Code, "cause", f.Cause, "detail", f.Detail)
	return finding
}

func (m *Machine) stopInfrastructureFailure(ctx context.Context, err error) error {
	return m.recordStopFailure(ctx, err, nil, false)
}

func (m *Machine) recordStopFailure(ctx context.Context, err error, stop *infrastructureStop, deferred bool) error {
	previous := m.claim.InfrastructureFailure
	finding := m.infrastructureFailure(ctx, fault.StopWorker, CauseStopRefused, err)
	if finding == nil {
		return err
	}
	if stop == nil && previous != nil {
		stop = previous.PendingStop
	}
	if finding.Code != fault.UnknownCode || deferred || previous != nil && previous.PendingStop != nil {
		m.claim.InfrastructureFailure.PendingStop = stop
	}
	if finding.Class == fault.Permanent {
		m.disarmAll()
		why := storetext.FarSideError(fmt.Sprintf("%s: %s", finding.Label(), m.claim.InfrastructureFailure.Detail))
		return errors.Join(err, m.persistEndedClaim(ctx, StateFailed, CauseUnrecorded, why))
	}
	saved := m.persist(ctx)
	if deferred {
		m.armInfrastructureStop()
	}
	return errors.Join(err, saved)
}

func (m *Machine) armInfrastructureStop() {
	if _, armed := m.timers[TimerInfrastructureStop]; armed {
		return
	}
	if m.claim.InfrastructureChanged && m.owedWrite != nil {
		m.arm(TimerInfrastructureStop, m.deps.Timeouts.Probe, "")
		return
	}
	f := m.claim.InfrastructureFailure
	if f == nil || f.PendingStop == nil || f.Class != fault.Transient.String() {
		if m.claim.ExecutionStopOwed && (f == nil || f.Stage != fault.StopWorker || f.Class == fault.Transient.String()) {
			m.arm(TimerInfrastructureStop, max(time.Second, m.deps.Timeouts.Probe), "")
		}
		return
	}
	due := f.At.Add(fault.Backoff(f.Retry))
	m.arm(TimerInfrastructureStop, max(0, due.Sub(m.deps.Clock.Now())), "")
}

func observeInfrastructureStop(m *Machine, ctx context.Context, ev Event) error {
	o := ev.(RuntimeObservation).Observation
	if m.scopeStore() != nil {
		return m.observePendingScopeLiveness(ctx, o)
	}
	loc := m.claim.UnconfirmedInfrastructureStop()
	if loc == nil || !confirmsTaskProcessEnd(*loc, o) {
		return nil
	}
	if loc.Sandbox != nil {
		reader, ok := m.deps.Runtime.(runtime.TaskScopeEndReader)
		if !ok {
			return nil
		}
		ended, err := reader.TaskScopeEnd(ctx, *loc, loc.Sandbox.Generation)
		if err != nil || !ended {
			return err
		}
	}
	if current := m.claim.Locator; current != nil && observesProcess(*current, o) {
		m.markObservedProcessEnd(o)
	}
	if m.claim.InfrastructureFailure.PendingStop != nil {
		return m.settleInfrastructureStop(ctx, *loc)
	}
	return m.persist(ctx)
}

func (m *Machine) observePendingScopeLiveness(ctx context.Context, observation runtime.Observation) error {
	loc := m.claim.Locator
	if loc == nil || !observesProcess(*loc, observation) {
		return nil
	}
	if observation.Kind == runtime.Alive && m.claim.UncertainStreak > 0 {
		return m.probePendingScopeLiveness(ctx, *loc)
	}
	return m.recordPendingScopeLiveness(ctx, *loc, observation)
}

func (m *Machine) probePendingScopeLiveness(ctx context.Context, loc runtime.Locator) error {
	observation, err := m.deps.Runtime.Probe(ctx, loc)
	if err != nil {
		observation = runtime.Observation{Kind: runtime.Uncertain, Locator: loc}
	}
	return m.recordPendingScopeLiveness(ctx, loc, observation)
}

func (m *Machine) recordPendingScopeLiveness(ctx context.Context, loc runtime.Locator, observation runtime.Observation) error {
	if observation.Displaced || !observesProcess(loc, observation) {
		return nil
	}
	switch observation.Kind {
	case runtime.Uncertain:
		m.claim.UncertainStreak++
	case runtime.Alive:
		if m.claim.UncertainStreak == 0 {
			return nil
		}
		m.claim.UncertainStreak = 0
	default:
		return nil
	}
	return m.persist(ctx)
}

func retryInfrastructureStop(m *Machine, ctx context.Context, _ Event) error {
	if m.claim.InfrastructureChanged {
		return nil
	}
	if st := m.scopeStore(); st != nil {
		return m.retryStoredExecutionStops(ctx, st)
	}
	f := m.claim.InfrastructureFailure
	if f == nil || f.PendingStop == nil || f.Class != fault.Transient.String() {
		return nil
	}
	stop := f.PendingStop
	action := processStop{loc: &stop.Locator, release: stop.Release, session: stop.Session, sessionFile: stop.SessionFile}
	if err := m.makeStop(ctx, action); err != nil {
		return m.recordStopFailure(ctx, err, stop, true)
	}
	return m.settleInfrastructureStop(ctx, stop.Locator)
}

func (m *Machine) settleInfrastructureStop(ctx context.Context, loc runtime.Locator) error {
	f := m.claim.InfrastructureFailure
	if f == nil || f.PendingStop == nil || f.PendingStop.Locator.Incarnation != loc.Incarnation {
		return nil
	}
	next := *f
	next.PendingStop = nil
	m.claim.InfrastructureFailure, m.claim.InfrastructureChanged = &next, true
	m.stopUnconfirmed = false
	m.disarm(TimerInfrastructureStop)
	return m.persist(ctx)
}
