package runtime

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// IssueSleeper suspends the actor of a quiet issue, or the project's controller actor, and resumes it, and keeps its
// agents' processes across both: a Legion actor suspends and resumes with the same processes. The daemon's quiet
// decision calls it after the quiet period when nothing holds the actor. A runtime that cannot do that without ending
// the agents' processes does not implement it: the Agent Sandbox runtime deletes a pod at a suspend, so a Legion v2 pod
// on it never sleeps.
//
// The owner record of the actor holds each step of a transition before the step starts, and the opens that the
// actor's agents owe, so that a daemon that starts again finishes the transition or ends it with the actor running
// (SettleIssue). A key names the actor: its issue, or the controller's claim token (QuietKey).
type IssueSleeper interface {
	// SleepIssue suspends the actor of key, under the actor's lock, in the steps of the order. It answers what the
	// record holds once the call ends: asleep, running, or a transition that did not end, which SettleIssue finishes.
	// An error that wraps ErrSleepRefused says that the actor runs and its record holds no transition.
	SleepIssue(ctx context.Context, key string, order SleepOrder) (IssueSleep, error)
	// SettleIssue finishes the transition that the record of the actor uid holds, under the actor's lock, and then
	// resumes the actor when it is intended suspended and resume is set or a wake owes its resume. A record that no
	// longer names a live actor answers an error that wraps ErrNoActor.
	SettleIssue(ctx context.Context, uid string, resume bool) (IssueSleep, error)
	// IssueSleeps reads each actor, of an issue or of the controller, that is recorded suspended or in a transition.
	IssueSleeps(ctx context.Context) ([]IssueSleep, error)
}

// SuspendAgent is one agent that a quiet suspend closes, as its launcher last reported it. Connection counts the
// launcher connections of the daemon: a later connection has a larger one.
type SuspendAgent struct {
	Token      claim.Token
	Generation uint64
	Connection uint64
}

// SlotAnswer is what one configured slot of the actor runs once its agents are released, on the connection that
// Connection numbers, with the status that its launcher answered: Generation 0 when the slot runs no agent, and then
// an empty status.
type SlotAnswer struct {
	Token      claim.Token
	Generation uint64
	Connection uint64
	Status     shimwire.LauncherAdmissionStatus
}

// SleepOrder is what SleepIssue does. Under the actor's lock, it records the transition with the agents that it
// closes, closes the turn admission of each agent, releases each agent's roles and registration, takes a current
// answer from every configured slot, asks Final, records the suspend with Final's deadline, calls Armed, and calls
// the suspend. A step that fails, or a callback that refuses, ends the transition with the actor running, and each
// agent it closed owes an open, which the runtime sends until the agent's launcher confirms it.
type SleepOrder struct {
	Transition string
	Agents     []SuspendAgent
	// Closed, when set, is asked with the status that each agent's close answered. An error calls the suspend off.
	Closed func(agent SuspendAgent, status shimwire.LauncherAdmissionStatus) error
	// Final is asked with the UID of the actor and the answer of every configured slot, once each agent is released.
	// It answers the earliest deadline of the agents, zero when none has one, or an error that calls the suspend off.
	Final func(uid string, slots []SlotAnswer) (time.Time, error)
	// Armed, when set, is told the deadline once the record holds the suspend, before the call.
	Armed func(deadline time.Time)
}

// IssueSleep is what the owner record holds of an actor that sleeps or is in a transition.
type IssueSleep struct {
	// Key is the key of the quiet decision: the issue, or the controller's claim token.
	Key string
	UID string
	// Transition and Phase are the transition that started and did not end; both are empty when none did.
	Transition, Phase string
	Asleep            bool
	// Deadline is the earliest timer deadline recorded with the sleep, and zero when there is none.
	Deadline time.Time
	// ResumeOwed says that a wake came while the actor was intended suspended or in a transition.
	ResumeOwed bool
}

var (
	// ErrSleepRefused says that the actor runs and its record holds no transition: a step before the suspend failed,
	// a callback refused, or Agent Substrate refused the suspend.
	ErrSleepRefused = errors.New("the runtime did not put the actor to sleep")
	// ErrSleepHeld says that the runtime's own read holds the actor awake.
	ErrSleepHeld = errors.New("the runtime holds the actor awake")
	// ErrNoActor says that no live record names the actor.
	ErrNoActor = errors.New("no live actor record names the actor")
)

// QuietKey is the key of the quiet decision of the actor that the claim's agent runs in: the issue of an issue
// role's claim, or the controller's claim token for the project's controller.
func QuietKey(token claim.Token) (string, bool) {
	if token.IsController() {
		return string(token), true
	}
	return token.Issue()
}

// AgentAdmitter gives the launcher of an agent's run an admission order and returns the status after it.
type AgentAdmitter interface {
	AgentAdmission(ctx context.Context, token claim.Token, podUID string, generation uint64, op shimwire.AdmissionOp) (shimwire.LauncherAdmissionStatus, error)
}

// ReleaseTaker says whether the launcher of an agent takes the orders of a suspend: the close that counts what the
// agent still has to send, and the release (shimwire.LauncherOrderRelease). The quiet decision suspends no actor with
// an agent whose launcher does not.
type ReleaseTaker interface {
	TakesRelease(token claim.Token, podUID string) bool
}
