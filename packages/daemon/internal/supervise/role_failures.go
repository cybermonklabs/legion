package supervise

import (
	"slices"
	"time"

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
// try raises, so a launch and a kind name one failure however often it is handed on. Task is the key of the
// task the launch worked, and TaskIssue the issue that holds it where that is not the claim's own issue.
type RoleFailure struct {
	Claim     Claim
	Kind      RoleFailureKind
	Cause     FailureCause
	Detail    string
	Task      string
	TaskIssue string
	Launch    uint64
	At        time.Time
}

// roleFailed hands the failure to Deps.RoleFailed once the claim's write that counted it is made. It counts
// nothing: the claim's budgets stay the one count of its failures.
func (m *Machine) roleFailed(kind RoleFailureKind, cause FailureCause, detail string) {
	if m.deps.RoleFailed == nil || m.claim.Issue == "" {
		return
	}
	var task, owner string
	if pending := m.claim.Pending; HoldsTask(pending) {
		task = pending.PlanTask
		if pending.TaskLaunch != nil && pending.TaskLaunch.Issue != m.claim.Issue {
			owner = pending.TaskLaunch.Issue
		}
	}
	m.awaitRecord(afterRecord{failures: []RoleFailure{{Claim: m.current(), Kind: kind, Cause: cause, Detail: detail,
		Task: task, TaskIssue: owner, Launch: m.claim.Generation, At: m.deps.Clock.Now()}}})
}

// processLost records the end of a process that had been ready. The launch failure its relaunch then charges
// is the same end, so startFailed records no failed start for it.
func (m *Machine) processLost(o runtime.Outcome) {
	if !Charges(o) || slices.Contains(unready, m.claim.State) {
		return
	}
	m.roleFailed(RoleProcessLost, CauseDied, string(m.claim.LastDeathCause))
}

func (m *Machine) startFailed(o runtime.Outcome) {
	cause := failureCause(o)
	if cause == CauseDied && !slices.Contains(unready, m.claim.State) {
		return
	}
	m.roleFailed(RoleStartFailed, cause, m.claim.lastLaunchFailureCause())
}
