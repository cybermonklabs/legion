package runtime

import (
	"context"
	"errors"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// IssueSleeper puts the pod or the actor of a quiet issue to sleep and wakes it, and keeps its agents' processes
// across both: a Legion actor suspends and resumes with the same processes. The daemon's quiet decision calls it
// after the quiet period when nothing holds the issue. A runtime that cannot do that without ending the agents'
// processes does not implement it: the Agent Sandbox runtime deletes a pod at a suspend, so a Legion v2 pod on it
// never sleeps.
//
// The calls record each step before the next starts, so that a daemon that starts again finds an unfinished
// transition (IssueSleeps) and finishes or ends it.
type IssueSleeper interface {
	// RecordIssueSleep records that transition starts to put the issue to sleep, before the quiet decision closes
	// turn admission. It refuses with ErrSleepHeld when the runtime's own read holds the issue.
	RecordIssueSleep(ctx context.Context, issue, transition string) error
	// SleepIssue puts the issue to sleep and records it asleep. For an actor it calls SuspendActor, and sends it
	// again until it gets a response. It returns ErrSleepRefused when the runtime refused it; the issue then runs.
	SleepIssue(ctx context.Context, issue, transition string) error
	// MarkIssueAwake records that the issue runs, and ends the transition, without a call to the runtime: after an
	// abort, or when an agent of an issue recorded asleep reports that it runs.
	MarkIssueAwake(ctx context.Context, issue string) error
	// WakeIssue records that the issue runs, and then resumes what sleeps.
	WakeIssue(ctx context.Context, issue string) error
	// IssueSleeps reads each issue recorded asleep or in a transition.
	IssueSleeps(ctx context.Context) ([]IssueSleep, error)
}

// IssueSleep is what is recorded of an issue that sleeps, or of one whose transition did not end.
type IssueSleep struct {
	Issue string
	// Transition is the transition that started and did not end; it is empty when the issue sleeps.
	Transition string
	Asleep     bool
}

var (
	// ErrSleepRefused says that the runtime refused to put the issue to sleep. It runs.
	ErrSleepRefused = errors.New("the runtime refused to put the issue to sleep")
	// ErrSleepHeld says that the runtime's own read holds the issue awake.
	ErrSleepHeld = errors.New("the runtime holds the issue awake")
)

// AgentAdmitter gives the launcher of an agent's run an admission order and returns the status after it.
type AgentAdmitter interface {
	AgentAdmission(ctx context.Context, token claim.Token, podUID string, generation uint64, op shimwire.AdmissionOp) (shimwire.LauncherAdmissionStatus, error)
}
