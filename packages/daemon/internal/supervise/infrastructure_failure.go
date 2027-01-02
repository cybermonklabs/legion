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
	ID       string         `json:"id"`
	Stage    fault.Op       `json:"stage"`
	Boundary fault.Boundary `json:"boundary"`
	Class    string         `json:"class"`
	Code     string         `json:"code"`
	Cause    FailureCause   `json:"cause"`
	Detail   string         `json:"detail"`
	At       time.Time      `json:"at"`
	Retry    int            `json:"retry,omitempty"`
}

func (c Claim) PermanentInfrastructureFailure() *InfrastructureFailure {
	if f := c.InfrastructureFailure; c.State == StateFailed && f != nil && f.Class == fault.Permanent.String() && f.At.Equal(c.FailedAt) {
		return f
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
	if stage == fault.LaunchWorker && finding.Op == fault.RegisterWorker {
		stage, cause = fault.RegisterWorker, CauseNeverRegistered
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

func (m *Machine) registrationInfrastructureFailure(ctx context.Context, outcome runtime.Outcome, never string) bool {
	if outcome != runtime.OutcomeNeverRegistered || m.claim.State != StateLaunching || m.claim.Locator == nil || m.claim.Locator.Sandbox == nil {
		return false
	}
	if _, connected := m.deps.Conns.Conn(m.claim.Token); connected {
		return false
	}
	return m.infrastructureFailure(ctx, fault.RegisterWorker, CauseNeverRegistered, &fault.Error{
		Boundary: fault.WorkerRuntimeBoundary, Op: fault.RegisterWorker, Class: fault.Transient,
		Code: "RegistrationTimeout", Err: errors.New(never),
	}) != nil
}

func (m *Machine) stopInfrastructureFailure(ctx context.Context, err error) error {
	finding := m.infrastructureFailure(ctx, fault.StopWorker, CauseStopRefused, err)
	if finding == nil {
		return err
	}
	if finding.Class == fault.Permanent {
		m.disarmAll()
		why := storetext.FarSideError(fmt.Sprintf("%s: %s", finding.Label(), m.claim.InfrastructureFailure.Detail))
		return errors.Join(err, m.persistEndedClaim(ctx, StateFailed, CauseUnrecorded, why))
	}
	return errors.Join(err, m.persist(ctx))
}
