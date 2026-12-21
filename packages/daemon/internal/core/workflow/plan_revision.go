package workflow

// PlanStepKey is the pair that anchors the same step in two plan versions.
type PlanStepKey struct {
	Role string
	Key  string
}

// OldPlanStep adds the attempt history that breaks ties between equal-length alignments.
// Running counts as started whether or not Started was also set.
type OldPlanStep struct {
	PlanStepKey
	Running bool
	Started bool
}

// PlanStepPair associates zero-based indices in the old and new definitions.
// Previous == -1 means a step was added; Next == -1 means a step was removed.
// Otherwise the old step stays and uses the new definition at its next attempt.
type PlanStepPair struct {
	Previous int
	Next     int
}

// AlignPlanSteps anchors a longest common subsequence of (role, key) pairs. An
// alignment of the same length wins if it matches more running steps, then more
// started steps. Among the remaining ties, prefer the lexicographically earliest
// list of old indices, then the earliest list of new indices.
//
// Before, between and after anchors, pair the first unmatched steps in order, then
// list any surplus old steps as removals and any surplus new steps as additions.
// Each index appears once and the indices on each side ascend, ignoring -1.
func AlignPlanSteps(old []OldPlanStep, next []PlanStepKey) []PlanStepPair {
	if len(old) == 0 && len(next) == 0 {
		return nil
	}

	width := len(next) + 1
	// best[i,j] is the best score attainable from the two suffixes. Score stores
	// no choices: reconstruction can take the earliest pair admitting this score.
	var best []planStepScore
	if len(old) != 0 && len(next) != 0 {
		best = make([]planStepScore, (len(old)+1)*width)
	}
	for i := len(old) - 1; i >= 0 && len(next) != 0; i-- {
		for j := len(next) - 1; j >= 0; j-- {
			at := i*width + j
			score := best[at+1]
			if lower := best[at+width]; lower.betterThan(score) {
				score = lower
			}
			if old[i].PlanStepKey == next[j] {
				if matched := best[at+width+1].plus(old[i]); matched.betterThan(score) {
					score = matched
				}
			}
			best[at] = score
		}
	}

	var want planStepScore
	if len(best) != 0 {
		want = best[0]
	}
	pairs := make([]PlanStepPair, 0, len(old)+len(next)-want.matched)
	oldAt, nextAt := 0, 0
	gap := func(oldEnd, nextEnd int) {
		for oldAt < oldEnd && nextAt < nextEnd {
			pairs = append(pairs, PlanStepPair{oldAt, nextAt})
			oldAt++
			nextAt++
		}
		for ; oldAt < oldEnd; oldAt++ {
			pairs = append(pairs, PlanStepPair{oldAt, -1})
		}
		for ; nextAt < nextEnd; nextAt++ {
			pairs = append(pairs, PlanStepPair{-1, nextAt})
		}
	}
	for i := 0; want.matched > 0 && i < len(old); i++ {
		for j := nextAt; j < len(next); j++ {
			if old[i].PlanStepKey != next[j] {
				continue
			}
			suffix := best[(i+1)*width+j+1]
			if suffix.plus(old[i]) != want {
				continue
			}
			// For the same old index, an earlier new index leaves a superset of
			// the possible suffix matches, so it cannot worsen the old-index tie.
			gap(i, j)
			pairs = append(pairs, PlanStepPair{i, j})
			oldAt, nextAt, want = i+1, j+1, suffix
			break
		}
	}
	gap(len(old), len(next))
	return pairs
}

type planStepScore struct {
	matched, running, started int
}

func (s planStepScore) betterThan(other planStepScore) bool {
	if s.matched != other.matched {
		return s.matched > other.matched
	}
	if s.running != other.running {
		return s.running > other.running
	}
	return s.started > other.started
}

func (s planStepScore) plus(step OldPlanStep) planStepScore {
	s.matched++
	if step.Running {
		s.running++
	}
	if step.Started || step.Running {
		s.started++
	}
	return s
}
