package sim

import "time"

// recordedMergeRule is the merge rule that keeps the record's own merges: each entry leaves its
// queue at the moment the record shows it leaving, merged or removed as the record shows it,
// and never before it entered the queue in the run or before the moment the rule is asked at. A
// stay the record never ends never ends here either.
type recordedMergeRule struct{}

// Next answers the earliest recorded exit of q's entries, by pull request number where two fall
// in one instant.
func (recordedMergeRule) Next(q Queue, at time.Time) (MergeOutcome, bool) {
	var next MergeOutcome
	found := false
	for _, entry := range q.Entries {
		if entry.RecordedExited.IsZero() {
			continue
		}
		leaves := entry.RecordedExited
		if leaves.Before(entry.Entered) {
			leaves = entry.Entered
		}
		if leaves.Before(at) {
			leaves = at
		}
		outcome := MergeOutcome{
			PullRequest: entry.PullRequest,
			At:          leaves,
			Merged:      entry.RecordedMerged,
			Cause:       entry.RecordedCause,
		}
		if !found || outcome.At.Before(next.At) ||
			(outcome.At.Equal(next.At) && outcome.PullRequest < next.PullRequest) {
			next, found = outcome, true
		}
	}
	return next, found
}

func init() {
	mustRegister(Merge, Rule[MergeRule]{
		Name: "recorded",
		Doc:  "leave each entry of a queue at the moment the record shows it leaving",
		New:  func(Params) (MergeRule, error) { return recordedMergeRule{}, nil },
	})
}
