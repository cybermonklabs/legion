package api

import "slices"

// 20261227233926 missing-independent-passes: a task waiting at its merge gate can name the
// implementation tasks whose current independent pass it needs in missingIndependentPasses.
// Each entry names a task and its required head when known. An older caller keeps its attestation
// wait and receives no new field.
const missingIndependentPassesContract = 20261227233926

func init() {
	registerEntry(contractEntry{
		id: missingIndependentPassesContract, slug: "missing-independent-passes",
		bands: []stateNarrowing{{contract: missingIndependentPassesContract, issue: withoutMissingIndependentPasses,
			dropped: "each task's missingIndependentPasses"}},
	})
}

func withoutMissingIndependentPasses(issue Issue) (Issue, bool) {
	if !slices.ContainsFunc(issue.Tasks, func(task TaskView) bool {
		return len(task.MissingIndependentPasses) != 0
	}) {
		return issue, false
	}
	issue.Tasks = slices.Clone(issue.Tasks)
	for i := range issue.Tasks {
		issue.Tasks[i].MissingIndependentPasses = nil
	}
	return issue, true
}
