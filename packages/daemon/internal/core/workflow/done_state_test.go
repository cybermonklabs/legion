package workflow

import "testing"

// A task past its last place is done where it merges, whatever the plan: only the merge's gate
// attests the task that merges, so no task that merges stands passed (doneState; the loader
// refuses such a row, mergeContract). It is the premise "a loaded passed task merges nothing" that
// CHECK's copy of S3 reads. Its controls: a task that does not merge is passed on an attesting plan,
// waiting for its attestation, and done on a plan that does not attest.
func TestAMergingTaskPastItsLastPlaceIsDoneNotPassed(t *testing.T) {
	t.Parallel()
	merging := Task{ID: "a", Line: []LineStep{
		{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true},
		{Phase: Merging, Role: Merger, Claim: cMerger},
	}}
	plain := Task{ID: "b", Line: []LineStep{{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true}}}
	for _, c := range []struct {
		name    string
		attests bool
		task    Task
		want    TaskState
	}{
		{name: "a merging task on an attesting plan", attests: true, task: merging, want: TaskDone},
		{name: "a merging task on a plan that does not attest", task: merging, want: TaskDone},
		{name: "control: a task that does not merge on an attesting plan", attests: true, task: plain, want: TaskPassed},
		{name: "control: a task that does not merge on a plan that does not attest", task: plain, want: TaskDone},
	} {
		if got := doneState(State{Attests: c.attests}, c.task); got != c.want {
			t.Errorf("%s: past its last place it is %s, want %s", c.name, got, c.want)
		}
	}
}
