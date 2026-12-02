package sim

import "time"

// recordedMergeRule is the merge rule that keeps the record's own merges: every pull request
// enters the queue as soon as it asks, each entry leaves it at the moment the record shows it
// leaving, merged or removed as the record shows it, and never before it entered the queue in
// the run. A stay the record never ends never ends here either.
type recordedMergeRule struct{}

// Step lets in every pull request waiting to enter, takes out each entry whose recorded exit
// has come, and asks to be read again at the earliest recorded exit still ahead.
func (recordedMergeRule) Step(q Queue, at time.Time) MergeStep {
	var step MergeStep
	for _, entry := range q.Waiting {
		step.Enters = append(step.Enters, entry.PullRequest)
	}
	for _, entry := range q.Entries {
		if entry.RecordedExited.IsZero() {
			continue
		}
		leaves := entry.RecordedExited
		if leaves.Before(entry.Entered) {
			leaves = entry.Entered
		}
		if !leaves.After(at) {
			step.Leaves = append(step.Leaves, MergeOutcome{
				PullRequest: entry.PullRequest,
				Merged:      entry.RecordedMerged,
				Cause:       entry.RecordedCause,
			})
			continue
		}
		if step.Next.IsZero() || leaves.Before(step.Next) {
			step.Next = leaves
		}
	}
	return step
}

func init() {
	mustRegister(Merge, Rule[MergeRule]{
		Name: "recorded",
		Doc:  "leave each entry of a queue at the moment the record shows it leaving",
		New:  func(Params) (MergeRule, error) { return recordedMergeRule{}, nil },
	})
}
