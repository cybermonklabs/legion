package core

import "slices"

type Time int64

type EffectID int64

type Bound string

const RoleTopicPrefix = "notifications.role."

const (
	StartBound   Bound = "start"
	DeliverBound Bound = "deliver"
)

type Open struct {
	Kind      string
	Subject   string
	Episode   int64
	Owner     string
	WorkLimit Bound
	Until     Time
}

type Outcome string

const (
	Started   Outcome = "started"
	Delivered Outcome = "delivered"
	Advanced  Outcome = "advanced"
)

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

type Close struct {
	Kind    string
	Subject string
	Episode int64
	Outcome Outcome
}

type Moot struct {
	Kind    string
	Subject string
	Episode int64
	By      Withdrawal
}

type Withdrawal string

const (
	EntrySuperseded Withdrawal = "entry_superseded"
	TaskWithdrawn   Withdrawal = "task_withdrawn"
	NoLongerWanted  Withdrawal = "no_longer_wanted"
	Backlog         Withdrawal = "backlog"
	ProjectPause    Withdrawal = "project_pause"
	RunEnd          Withdrawal = "run_end"
	NothingToTell   Withdrawal = "nothing_to_tell"
)

func CurrentAttestationPass(verdict, sourceHead, passedHead, input string, plannedInputs func() []string) bool {
	return verdict == "pass" && sourceHead == passedHead && slices.Contains(plannedInputs(), input)
}

// AttestationForward records whether a read preserved a pass across a change of head.
type AttestationForward struct {
	From    string
	To      string
	Carries bool
}

// Covers reports whether a pass reaches the pull request's head without new implementation.
func (f AttestationForward) Covers(from, to string) bool {
	return from == to || from != "" && f == (AttestationForward{From: from, To: to, Carries: true})
}

// MergeImplementations keeps the merging task's own work and its inputs still owed to the protected base.
func MergeImplementations(task string, implements bool, inputs []string, onProtectedBase func(string) bool) []string {
	var included []string
	for _, id := range inputs {
		if !onProtectedBase(id) {
			included = append(included, id)
		}
	}
	if implements && !slices.Contains(included, task) {
		included = append(included, task)
	}
	return included
}

// WaitsAtMergeGate identifies an attestation wait after the merging task's final numbered step.
func WaitsAtMergeGate(attestationWait, merges bool, at, steps int64) bool {
	return attestationWait && merges && at > 0 && at == steps
}

// AttestedPass is one pass of an implementation, as either gate reads it: the agent of the step
// the attestation was made at, empty where that step names none, and whether the pass is current
// for the head it attests (CurrentAttestationPass).
type AttestedPass struct {
	Agent   string
	Current bool
}

// IndependentPassStands reports whether an implementation holds a current pass from a named agent
// that wrote none of it. It is the one decision both the workflow core and the engine ask, and it
// reads no store and no state: each caller maps its own records into authors and passes.
//
// It fails closed. authorsKnown is false where the task has no implementing step, or where one of
// them names no agent, and an empty author list is read the same way whatever a caller claims
// about it: no pass can be read as independent of work whose writers cannot be named. A pass whose
// step names no agent establishes nobody, so it is no independent pass either.
func IndependentPassStands(authors []string, authorsKnown bool, passes []AttestedPass) bool {
	if !authorsKnown || len(authors) == 0 {
		return false
	}
	for _, pass := range passes {
		if pass.Current && pass.Agent != "" && !slices.Contains(authors, pass.Agent) {
			return true
		}
	}
	return false
}
