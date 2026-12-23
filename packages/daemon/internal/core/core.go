// Package core holds what every pure core of the daemon shares: runner time, effect identities and
// the three effects through which a core tells the composed step (internal/core/daemon) about its
// obligations. A core emits Open once, in the step that applies the event that creates the
// obligation; Close in the step that applies its work outcome; Moot in the step that applies a
// withdrawing event of its producer. The composed step owns everything after that: the creation
// time, the deadline and the points, the owner notice and the issue's alert, the outage item and the
// carriage of a notice. A core stores no deadline or point of an obligation.
//
// It also holds the words the workflow core shares with the rest of the daemon (words.go): the
// phase and role spellings, and the refusals the completion route answers before the fact. It
// imports no other Legion package, so internal/phase, internal/claim and internal/intake take those
// words from it without an import cycle, also through the cores' in-package tests.
package core

import "slices"

// Time is the runner's monotone time in milliseconds. Each event carries it; a core never reads a
// clock.
type Time int64

// EffectID names one effect; 0 names none.
type EffectID int64

// Bound names the work limit of an obligation. The composed step reads its duration from the Limits
// of the core that opened the obligation.
type Bound string

const (
	StartBound Bound = "start"
	// DeliverBound: a task is owed to a worker whose session runs, or whose own turn ended with the
	// task still owed.
	DeliverBound Bound = "deliver"
)

// Open creates the obligation (Kind, Subject, Episode), owed by Owner. Its work limit is the Bound
// WorkLimit when Until is 0. A nonzero Until is the time the work limit ends, for a limit the event
// names itself, such as a declared wait's.
type Open struct {
	Kind      string
	Subject   string
	Episode   int64
	Owner     string
	WorkLimit Bound
	Until     Time
}

// Outcome names the work that ends an obligation.
type Outcome string

const (
	Started   Outcome = "started"
	Delivered Outcome = "delivered"
	Advanced  Outcome = "advanced"
)

// ValidOutcome says whether outcome is a work outcome of kind: the kinds the workflow core opens,
// `start` and `step`. No core in this release opens a `deliver`, `wait` or `notice` obligation, so a
// Close of any of them is refused like any unknown kind's; each comes back with the core that opens
// it.
func ValidOutcome(kind string, outcome Outcome) bool {
	switch kind {
	case "start":
		return outcome == Started
	case "step":
		return outcome == Delivered || outcome == Advanced
	default:
		return false
	}
}

// Close ends the obligation (Kind, Subject, Episode) at its work outcome.
type Close struct {
	Kind    string
	Subject string
	Episode int64
	Outcome Outcome
}

// Moot ends the obligation (Kind, Subject, Episode) because its producer withdrew it, By naming the
// withdrawing event.
type Moot struct {
	Kind    string
	Subject string
	Episode int64
	By      Withdrawal
}

// Withdrawal names why a producer withdrew an obligation. The composed step ends a Moot's entry by
// it, so each core maps its own reasons onto these words and on no other.
type Withdrawal string

const (
	// EntrySuperseded: a later entry of the same work took the task's place.
	EntrySuperseded Withdrawal = "entry_superseded"
	// TaskWithdrawn: the producer withdrew the task or the notice.
	TaskWithdrawn Withdrawal = "task_withdrawn"
	// NoLongerWanted: the agent the obligation is owed to is no longer wanted for it.
	NoLongerWanted Withdrawal = "no_longer_wanted"
	// Backlog: the issue moved to backlog.
	Backlog Withdrawal = "backlog"
	// ProjectPause: the project was paused.
	ProjectPause Withdrawal = "project_pause"
	// RunEnd: the run the obligation belongs to ended.
	RunEnd Withdrawal = "run_end"
	// NothingToTell: the task's render found nothing left to say.
	NothingToTell Withdrawal = "nothing_to_tell"
)

// CurrentAttestationPass reports whether an attestation passes at the input's current head
// and the current plan still names that input at the attester's recorded step.
func CurrentAttestationPass(verdict, sourceHead, passedHead, input string, plannedInputs func() []string) bool {
	return verdict == "pass" && sourceHead == passedHead && slices.Contains(plannedInputs(), input)
}
