package runtime

import (
	"context"
	"errors"
	"time"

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
	// SleepIssue puts the issue to sleep and records it asleep, with the order's deadline. For an actor it calls
	// SuspendActor, and sends it again until it gets a response or ctx ends. An error that wraps ErrSleepRefused
	// says that the issue runs: the runtime refused, or nothing was sent (the order's Proceed refused, or a step
	// before the call failed). Any other error says that the issue may sleep: the caller must wake it (WakeIssue)
	// before it counts as running, and the record keeps the transition until then.
	SleepIssue(ctx context.Context, issue string, order SleepOrder) error
	// MarkIssueAwake records that the issue runs, and ends the transition, without a call to the runtime: after an
	// abort, or when an agent of an issue recorded asleep reports that it runs.
	MarkIssueAwake(ctx context.Context, issue string) error
	// WakeIssue resumes what sleeps, and then records that the issue runs: the record says that it runs only once
	// the runtime has confirmed the resume. A resume of an issue that runs already succeeds.
	WakeIssue(ctx context.Context, issue string) error
	// IssueSleeps reads each issue recorded asleep or in a transition.
	IssueSleeps(ctx context.Context) ([]IssueSleep, error)
}

// SleepOrder is what SleepIssue does.
type SleepOrder struct {
	Transition string
	// Deadline is the earliest timer deadline of the issue's agents, and zero when none has one. The runtime records
	// it with the sleep, and IssueSleeps gives it back, so that the daemon resumes the issue before it.
	Deadline time.Time
	// Proceed, when set, is asked right before the runtime sends its suspend, after its own records, with the UID of
	// the pod or actor that it suspends. An error calls the suspend off: nothing is sent, and SleepIssue answers an
	// error that wraps ErrSleepRefused. The runtime holds its lock of the issue's pod or actor from before Proceed
	// until the suspend is recorded, so no launch or delete of it comes between.
	Proceed func(podUID string) error
}

// IssueSleep is what is recorded of an issue that sleeps, or of one whose transition did not end.
type IssueSleep struct {
	Issue string
	// Transition is the transition that started and did not end; it is empty when the issue sleeps.
	Transition string
	Asleep     bool
	// Deadline is the earliest timer deadline recorded with the sleep, and zero when there is none.
	Deadline time.Time
}

var (
	// ErrSleepRefused says that the issue runs: the runtime refused to put it to sleep, or nothing was sent.
	ErrSleepRefused = errors.New("the runtime did not put the issue to sleep")
	// ErrSleepHeld says that the runtime's own read holds the issue awake.
	ErrSleepHeld = errors.New("the runtime holds the issue awake")
)

// AgentAdmitter gives the launcher of an agent's run an admission order and returns the status after it.
type AgentAdmitter interface {
	AgentAdmission(ctx context.Context, token claim.Token, podUID string, generation uint64, op shimwire.AdmissionOp) (shimwire.LauncherAdmissionStatus, error)
}

// ReleaseTaker is an AgentAdmitter that says whether the launcher of an agent takes the orders of a suspend: the
// close that counts what the agent still has to send, and the release (shimwire.LauncherOrderRelease). The
// quiet decision suspends no issue with an agent whose launcher does not.
type ReleaseTaker interface {
	TakesRelease(token claim.Token, podUID string) bool
}
