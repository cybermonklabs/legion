package api

import "slices"

// 20261227204729 plan-moves: the state and an issue's record name the version of the plan the
// daemon runs, and each task shows when it last moved, the state of its own worker's claim and
// whether that worker is in a turn, so a reader does not take a draft for the work in progress. An
// issue imported into Dispatch's task workflow has its plan and tasks in Dispatch, so its state and
// record show none of these; the goal view shows the plan and tasks Dispatch holds. Where Dispatch
// selects no plan for such an issue, the goal view shows it with no plan, no tasks and
// `noPlanSelected: true`, so a reader does not take the missing plan for the default task. The goal
// state's 502 where it cannot take the tree's plans and tasks from Dispatch (api.GoalTasksRefusal)
// adds `reason`, the daemon's own sentence for the cause, beside the unchanged `error`; the refusal's
// row of shapeAnswer serves a caller below this entry the bare `error`.
const planMovesContract = 20261227204729

func init() {
	registerEntry(contractEntry{id: planMovesContract, slug: "plan-moves", bands: []stateNarrowing{
		{contract: planMovesContract, issue: withoutPlanMoves, dropped: "the issues' plan and task movement, worker state and worker turn, and noPlanSelected"},
	}})
}

func withoutPlanMoves(issue Issue) (Issue, bool) {
	moved := issue.Plan != nil || issue.NoPlanSelected
	issue.Plan, issue.NoPlanSelected = nil, false
	if slices.ContainsFunc(issue.Tasks, func(task TaskView) bool {
		return task.LastMovedAt != nil || task.WorkerState != "" || task.WorkerInTurn != nil
	}) {
		issue.Tasks = slices.Clone(issue.Tasks)
		for i := range issue.Tasks {
			issue.Tasks[i].LastMovedAt = nil
			issue.Tasks[i].WorkerState = ""
			issue.Tasks[i].WorkerInTurn = nil
		}
		moved = true
	}
	return issue, moved
}
