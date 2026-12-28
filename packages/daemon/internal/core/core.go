package core

import (
	"slices"
	"strings"
)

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

func TaskDelivered(mergeSelected, settledAtMerge bool) bool {
	return mergeSelected && settledAtMerge
}

type TaskInput struct {
	PassedHead, JoinedHead                            string
	Merges, Implements, SettledAtMerge                bool
	Running, StepsPassed, AtMergeGate, AtRetroOrMerge bool
	Returning                                         bool
}

func (in TaskInput) ReadyToAttest() bool {
	return in.StepsPassed || in.Merges && in.Running && (in.AtMergeGate || in.AtRetroOrMerge)
}

func (in TaskInput) AttestedRevision(self bool) (string, bool) {
	return in.PassedHead, in.PassedHead != "" && (self || in.ReadyToAttest() || in.Returning)
}

func ResolveJoinInputs(direct, inherited []string, attests bool,
	load func(string) (TaskInput, bool), pinned func(string) string, count func(string, string),
) bool {
	for group, ids := range [2][]string{direct, inherited} {
		for _, id := range ids {
			if group != 0 && slices.Contains(direct, id) {
				continue
			}
			need, ok := load(id)
			if !ok {
				return false
			}
			if RequiresMergedNeed(need.Merges, need.Implements, attests) {
				if !TaskDelivered(need.Merges, need.SettledAtMerge) {
					return false
				}
				continue
			}
			head, ready := need.AttestedRevision(false)
			if !ready {
				return false
			}
			count(id, head)
			if group == 0 && need.JoinedHead != "" && need.JoinedHead != head {
				key := "work:" + id
				if need.ReadyToAttest() || pinned(key) == need.JoinedHead {
					count(key, need.JoinedHead)
				}
			}
		}
	}
	return true
}

func CompletionRevisionKey(key string) bool {
	return !strings.HasPrefix(key, "attestation:") && !strings.HasPrefix(key, "head:") && !strings.HasPrefix(key, "read:")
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
