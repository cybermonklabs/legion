package taskgraph

import "slices"

type Scheduling struct {
	ResultAttempt       string
	ReleasedAttempt     string
	DependenciesStand   bool
	HeldDependencyMatch bool
	InputGraphComplete  bool
	NextChange          bool
	PriorChangeOwed     bool
	FailedWhenClosed    bool
	TestingInputsMoved  bool
	TakeApprovalHeld    bool
	LaunchApprovalHeld  bool
	Inputs              []InputFact
	Generated           *GeneratedDuty
}

type InputFact struct {
	Attempt          string
	Attests          bool
	RequiresDelivery bool
	WithoutCommit    bool
	Delegated        bool
	DelegatedStands  bool
	ReviewOwed       bool
	Independent      bool
}

type GeneratedDuty struct {
	Duty                string
	Source              string
	CurrentPull         bool
	MergeChecksStand    bool
	JoinedCarryOwed     bool
	IndependentRequired []string
}

type AttemptState struct {
	TaskKey      string
	Found        bool
	Current      bool
	Reported     bool
	PassStands   bool
	Delivered    bool
	LatestActive bool
	Outside      bool
	Decision     string
	Inputs       []Input
	Independent  []string
}

type Input struct {
	Attempt string
	Attests bool
}

func slotReady(issue Issue, slot Slot) (take, launch bool) {
	facts := slot.Scheduling
	if facts == nil {
		return slot.Ready, slot.LaunchReady
	}
	a := issue.Attempts[slot.Attempt]
	canLaunch := a.Found && a.Current && !a.Reported && !slot.Waiting && !facts.LaunchApprovalHeld &&
		!inputsHeld(issue, slot.Key, slot.Attempt, a.Inputs)
	if issue.Closed && slot.Role == "retro" {
		return false, canLaunch
	}
	if facts.NextChange && facts.PriorChangeOwed || !facts.DependenciesStand {
		return false, false
	}
	member := slices.ContainsFunc(issue.FailureRounds, func(round FailureRound) bool {
		return slices.Contains(round.Members, slot.Attempt) && !slices.Contains(round.Released, slot.Attempt)
	})
	inputs, ready := currentInputs(issue, *facts)
	launch = canLaunch && facts.HeldDependencyMatch && (member || ready && heldInputsMatch(issue, *facts, inputs, a.Inputs))
	if !ready || facts.TakeApprovalHeld || inputsHeld(issue, slot.Key, "", inputs) ||
		slot.Attempt == "" && facts.FailedWhenClosed || failedInRound(issue, slot.Attempt) {
		return false, launch
	}
	result := issue.Attempts[facts.ResultAttempt]
	if !result.Found {
		return !failedInRound(issue, facts.ReleasedAttempt), launch
	}
	if result.Outside && slot.Attempt == facts.ResultAttempt && result.LatestActive {
		return false, launch
	}
	if !result.Reported {
		return !result.LatestActive && (!facts.HeldDependencyMatch || !heldInputsMatch(issue, *facts, inputs, result.Inputs)), launch
	}
	if result.PassStands || facts.Generated != nil && facts.Generated.Duty != "merger" && a.Reported {
		return false, launch
	}
	return facts.TestingInputsMoved || !result.Delivered && result.Decision != "waiting", launch
}

func heldInputsMatch(issue Issue, facts Scheduling, current, held []Input) bool {
	if duty := facts.Generated; duty != nil && duty.Duty == "retro" && issue.Attempts[duty.Source].Delivered {
		return slices.Contains(held, Input{Attempt: duty.Source})
	}
	return sameInputs(current, held)
}

func currentInputs(issue Issue, facts Scheduling) ([]Input, bool) {
	if !facts.InputGraphComplete {
		return nil, false
	}
	if facts.Generated != nil {
		return generatedInputs(issue, *facts.Generated, facts.Inputs)
	}
	var inputs []Input
	for _, edge := range facts.Inputs {
		if edge.Delegated {
			if !edge.DelegatedStands {
				return nil, false
			}
			continue
		}
		if edge.WithoutCommit {
			continue
		}
		a := issue.Attempts[edge.Attempt]
		if !a.Found || !a.PassStands && !a.Delivered || edge.ReviewOwed || edge.RequiresDelivery && !a.Delivered {
			return nil, false
		}
		at := slices.IndexFunc(inputs, func(in Input) bool { return in.Attempt == edge.Attempt })
		if at < 0 {
			inputs = append(inputs, Input{Attempt: edge.Attempt, Attests: edge.Attests})
		} else {
			inputs[at].Attests = inputs[at].Attests || edge.Attests
		}
	}
	return inputs, true
}

func generatedInputs(issue Issue, duty GeneratedDuty, edges []InputFact) ([]Input, bool) {
	source := issue.Attempts[duty.Source]
	if !source.Found || !source.PassStands && !source.Delivered || len(edges) == 0 || edges[0].Attempt != duty.Source {
		return nil, false
	}
	inputs := []Input{{Attempt: duty.Source}}
	if duty.Duty == "production" || source.Delivered {
		return inputs, source.Delivered && (duty.Duty == "production" || duty.Duty == "retro")
	}
	if !duty.CurrentPull || duty.Duty == "merger" && !duty.MergeChecksStand || duty.JoinedCarryOwed || edges[0].ReviewOwed {
		return nil, false
	}
	independent := make(map[string]bool)
	for _, edge := range edges[1:] {
		check := issue.Attempts[edge.Attempt]
		if !check.Found || !check.PassStands || edge.ReviewOwed {
			return nil, false
		}
		inputs = append(inputs, Input{Attempt: edge.Attempt})
		if edge.Independent {
			for _, key := range check.Independent {
				independent[key] = true
			}
		}
	}
	return inputs, !slices.ContainsFunc(duty.IndependentRequired, func(key string) bool { return !independent[key] })
}

func sameInputs(a, b []Input) bool {
	return len(a) == len(b) && !slices.ContainsFunc(a, func(in Input) bool { return !slices.Contains(b, in) })
}

func failedInRound(issue Issue, attempt string) bool {
	return attempt != "" && slices.ContainsFunc(issue.FailureRounds, func(round FailureRound) bool {
		return slices.Contains(round.Failed, attempt)
	})
}

func inputsHeld(issue Issue, task, attempt string, inputs []Input) bool {
	return slices.ContainsFunc(issue.FailureRounds, func(round FailureRound) bool {
		shares := slices.ContainsFunc(inputs, func(in Input) bool { return in.Attests && slices.Contains(round.Inputs, in.Attempt) })
		if !shares || slices.Contains(round.Members, attempt) && !slices.Contains(round.Released, attempt) {
			return false
		}
		return !slices.ContainsFunc(round.Released, func(id string) bool { return issue.Attempts[id].TaskKey == task })
	})
}
