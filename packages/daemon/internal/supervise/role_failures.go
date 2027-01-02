package supervise

import (
	"context"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// RoleFailureKind says how one launch of a role failed, in the record Dispatch keeps of an issue's agents.
type RoleFailureKind string

const (
	// RoleStartFailed is a launch that ended before its process was ready: the runtime refused it, it never
	// registered, or its process ended first.
	RoleStartFailed RoleFailureKind = "start_failed"
	// RoleProcessLost is a process that had been ready and ended without a stop.
	RoleProcessLost RoleFailureKind = "process_lost"
)

// RoleFailure is one failure of one launch of a claim. Launch is the claim's generation, which each launch
// try raises, so a launch and a kind name one failure however often it is handed on.
type RoleFailure struct {
	Claim       Claim
	Kind        RoleFailureKind
	Cause       FailureCause
	Detail      string
	Task        string
	TaskBinding string
	Launch      uint64
	At          time.Time
}

type failureTaskLaunchKey struct{}

type failureTaskLaunch struct {
	task, binding string
}

// WithFailureTaskLaunch identifies the selected task of a start before its first delivery exists.
func WithFailureTaskLaunch(ctx context.Context, launch claim.TaskLaunch, proof claim.TaskLaunchProof) context.Context {
	return context.WithValue(ctx, failureTaskLaunchKey{}, failureTaskLaunch{launch.Task, proof.BindingID})
}

// The failure is saved with the claim write that counts it; the budget remains the only count.
func (m *Machine) roleFailed(kind RoleFailureKind, cause FailureCause, detail string, launch failureTaskLaunch) {
	if m.deps.RoleFailed == nil && m.deps.RoleFailuresWith == nil || m.claim.Issue == "" {
		return
	}
	if launch.task == "" && HoldsTask(m.claim.Pending) && m.claim.Pending.TaskLaunch == nil {
		launch.task = m.claim.Pending.PlanTask
	}
	m.awaitRecord(afterRecord{failures: []RoleFailure{{Claim: m.current(), Kind: kind, Cause: cause, Detail: detail,
		Task: launch.task, TaskBinding: launch.binding, Launch: m.claim.Generation, At: m.deps.Clock.Now()}}})
}

func (m *Machine) withRoleFailures(write func(context.Context) error) func(context.Context) error {
	if m.deps.RoleFailuresWith == nil {
		return write
	}
	failures := m.awaitingRecord.failures
	if m.owedWrite != nil && len(m.owedWrite.after.failures) != 0 {
		failures = append(slices.Clone(m.owedWrite.after.failures), failures...)
	}
	if len(failures) == 0 {
		return write
	}
	return func(ctx context.Context) error {
		return m.deps.RoleFailuresWith(ctx, failures, write)
	}
}

// processLost records the end of a process that had been ready. The launch failure its relaunch then charges
// is the same end, so startFailed records no failed start for it.
func (m *Machine) processLost(o runtime.Outcome) {
	if !Charges(o) || slices.Contains(unready, m.claim.State) {
		return
	}
	m.roleFailed(RoleProcessLost, CauseDied, string(m.claim.LastDeathCause), failureTaskLaunch{})
}

func (m *Machine) startFailed(o runtime.Outcome, launch failureTaskLaunch) {
	cause := failureCause(o)
	if cause == CauseDied && !slices.Contains(unready, m.claim.State) {
		return
	}
	m.roleFailed(RoleStartFailed, cause, m.claim.lastLaunchFailureCause(), launch)
}
