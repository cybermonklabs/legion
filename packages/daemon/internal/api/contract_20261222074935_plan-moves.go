package api

import "slices"

// State and issue records identify the running plan's version so a reader does not show a draft
// as work in progress. The task view shows when it last moved and the state of its own claim.
const planMovesContract = 20261222074935

func init() {
	registerEntry(contractEntry{id: planMovesContract, slug: "plan-moves", bands: []stateNarrowing{
		{contract: planMovesContract, issue: withoutPlanMoves, dropped: "the issues' plan and task movement and worker state"},
	}})
}

func withoutPlanMoves(issue Issue) (Issue, bool) {
	moved := issue.Plan != nil
	issue.Plan = nil
	if slices.ContainsFunc(issue.Tasks, func(task TaskView) bool {
		return task.LastMovedAt != nil || task.WorkerState != ""
	}) {
		issue.Tasks = slices.Clone(issue.Tasks)
		for i := range issue.Tasks {
			issue.Tasks[i].LastMovedAt = nil
			issue.Tasks[i].WorkerState = ""
		}
		moved = true
	}
	return issue, moved
}
