package api

// 20261204155717 tasks: `GET /legion/v1/state` and `GET /legion/v1/issues/{key}/record`
// serve the current plan's tasks under `tasks`, in task ID order. Each task names its state,
// needs, place, phase, branch, role, agent, the claim that works its current step (the claim of
// the step's open run, else the claim its start takes, which is not the agent's where the step is
// of another role than its agent's own), hold or stop reason, step wait and the agent's delivered
// step it waits for, counts, and its own pull request and merge wait. An issue with
// one task serves one entry; an issue with no plan rows or a caller below this entry gets no
// `tasks` key. For an issue with plan rows, `mergeWait` comes from `tasks[].mergeWait` for the
// task that merges. Another task can need that task. The issue has no `mergeWait` when the plan
// has no merging task or that task has no wait. For an issue with no plan rows, `mergeWait`
// describes the newest open pull request in the set, or the merge pull request if none is open.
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
