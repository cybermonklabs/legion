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

func RequiresMergedNeed(needMerges, needImplements, dependentAttestsInputs bool) bool {
	return needMerges && !(needImplements && dependentAttestsInputs)
}

func WaitsForDelivery(task, need string, needs func(string) []string, requiresDelivery func(string) bool) bool {
	var seen []string
	var visit func(string) bool
	visit = func(id string) bool {
		if id == need || slices.Contains(seen, id) {
			return false
		}
		seen = append(seen, id)
		return requiresDelivery(id) || slices.ContainsFunc(needs(id), visit)
	}
	return visit(task)
}
