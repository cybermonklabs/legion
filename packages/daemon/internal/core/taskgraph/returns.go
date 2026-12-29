package taskgraph

import "slices"

type ReturnBasis struct {
	Round   string
	CI      bool
	Reports []string
}

type FailureRound struct {
	ID        string
	Inputs    []string
	Members   []string
	Reports   []string
	Released  []string
	Failed    []string
	Fixes     []CIFix
	CITargets []string
}

type CIFix struct {
	Source string
	Fix    string
}

type ReturnAttempt struct {
	ID                 string
	Task               string
	TaskKey            string
	Current            bool
	Receipt            string
	Decision           string
	Attested           []string
	FailedTasks        []string
	FailedInputs       []string
	ContinuingFailures []string
	Delivered          bool
	Superseded         bool
	Cancelled          bool
	LeftHead           bool
}

func failureReturns(attempts []ReturnAttempt, rounds []FailureRound) map[string]*ReturnBasis {
	if len(rounds) == 0 {
		return nil
	}
	byID := make(map[string]ReturnAttempt, len(attempts))
	for _, attempt := range attempts {
		byID[attempt.ID] = attempt
	}
	returns := make(map[string]*ReturnBasis)
	for _, round := range rounds {
		var targets []string
		reports := slices.Clone(round.Reports)
		waiting := false
		for _, id := range round.Members {
			member, found := byID[id]
			if member.Cancelled && (member.Receipt == "" || member.Decision == "waiting") {
				continue
			}
			if !found || member.Receipt == "" || member.Decision == "waiting" && !member.LeftHead {
				waiting = waiting || !replacedChecker(member, round, byID)
				continue
			}
			reports = append(reports, member.Receipt)
			if member.Decision == "fail" && !member.Superseded {
				targets = append(targets, failedInputs(member, round, byID)...)
			} else if member.Decision == "fail" {
				for _, target := range member.ContinuingFailures {
					if slices.Contains(round.Failed, target) {
						targets = append(targets, target)
					}
				}
			}
		}
		slices.Sort(reports)
		basis := &ReturnBasis{Round: round.ID, Reports: slices.Compact(reports)}
		for _, id := range round.CITargets {
			if target, found := byID[id]; found && !target.Delivered {
				ci := *basis
				ci.CI = true
				returns[id] = &ci
			}
		}
		for _, fix := range round.Fixes {
			if slices.Contains(targets, fix.Source) && slices.Contains(round.Failed, fix.Fix) {
				targets = append(targets, fix.Fix)
			}
		}
		for _, id := range targets {
			if target, found := byID[id]; !found || target.Delivered {
				continue
			}
			if prior := returns[id]; prior != nil && prior.CI {
				continue
			}
			if waiting {
				returns[id] = nil
			} else if _, found := returns[id]; !found {
				returns[id] = basis
			}
		}
	}
	return returns
}

func replacedChecker(member ReturnAttempt, round FailureRound, byID map[string]ReturnAttempt) bool {
	if member.TaskKey == "" || !slices.Contains(round.Released, member.ID) {
		return false
	}
	return slices.ContainsFunc(round.Members, func(id string) bool {
		candidate := byID[id]
		return candidate.Current && candidate.TaskKey == member.TaskKey && !slices.Contains(round.Released, id)
	})
}

func failedInputs(member ReturnAttempt, round FailureRound, byID map[string]ReturnAttempt) []string {
	if member.FailedInputs != nil {
		return member.FailedInputs
	}
	if len(member.FailedTasks) == 0 {
		if len(member.Attested) == 0 {
			return []string{member.ID}
		}
		return slices.DeleteFunc(slices.Clone(member.Attested), func(id string) bool {
			return !slices.Contains(round.Failed, id) && len(member.Attested) != 1
		})
	}
	var inputs []string
	for _, id := range member.Attested {
		if input, ok := byID[id]; ok && (slices.Contains(member.FailedTasks, input.Task) || slices.Contains(member.FailedTasks, input.TaskKey)) {
			inputs = append(inputs, id)
		}
	}
	return inputs
}
