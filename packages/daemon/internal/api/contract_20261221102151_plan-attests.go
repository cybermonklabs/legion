package api

import "slices"

// 20261221102151 plan-attests: `register_plan` and the current plan in state and issue records
// report each task's `attests` task IDs next to its `needs`, as the store keeps them: the list
// the task's block gives or, where the block gives none, the list the upgrade filled from its
// needs. They omit the field when the task has neither list or the caller is below this entry.
// The request still identifies the plan document and version.
const planAttestsContract = 20261221102151

func init() {
	registerEntry(contractEntry{id: planAttestsContract, slug: "plan-attests",
		bands: []stateNarrowing{{contract: planAttestsContract, issue: withoutTaskAttests, dropped: "the tasks' explicit attestation targets"}},
	})
}

func withoutTaskAttests(issue Issue) (Issue, bool) {
	if !slices.ContainsFunc(issue.Tasks, func(task TaskView) bool { return task.Attests != nil }) {
		return issue, false
	}
	issue.Tasks = slices.Clone(issue.Tasks)
	for i := range issue.Tasks {
		issue.Tasks[i].Attests = nil
	}
	return issue, true
}
