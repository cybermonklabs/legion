package api

// 20261204155717 tasks: `GET /legion/v1/state` and `GET /legion/v1/issues/{key}/record`
// serve the current plan's tasks under `tasks`, in task ID order. Each task names its state,
// needs, place, phase, branch, role, agent, hold or stop reason, step wait and the agent's
// delivered step it waits for, counts, and its own pull request and merge wait. An issue with
// one task serves one entry; an issue with no plan rows or a caller below this entry gets no
// `tasks` key. The issue's pull request and merge wait remain those of its merging task.
const tasksContract = 20261204155717

func init() {
	registerEntry(contractEntry{
		id: tasksContract, slug: "tasks",
		bands: []stateNarrowing{
			{contract: tasksContract, issue: withoutTasks, dropped: "the issues' tasks"},
		},
	})
}

func withoutTasks(issue Issue) (Issue, bool) {
	moved := len(issue.Tasks) != 0
	issue.Tasks = nil
	return issue, moved
}
