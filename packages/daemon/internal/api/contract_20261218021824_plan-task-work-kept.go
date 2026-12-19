package api

// 20261218021824 plan-task-work-kept: register_plan refuses `409 PLAN_REFUSED` a later version
// that removes a task with implementation work, whatever the task's state but done or left (`409
// TASK_DONE`), and a run's first plan that leaves out such a task of the plan its first step would
// carry, or the task `default` of the default steps that step would write, with the reason `task
// <id> has implementation work (<work>), and removing implementation work needs a recorded
// disposition of it, which this release of Legion cannot take yet. Keep task <id> in the plan.`
// Implementation work is the task's own branch, a pull request the record reads as the task's in any
// state, or a run of the task, and what an earlier run of the issue left under the task's id and did
// not merge: a run of a step (`a run of step <n> in generation <g>`), the branch it ran on and an
// open pull request there. It also refuses a task that names more than 64 steps (plan.MostSteps).
// The reason for a change of a running task ends `Stop it with stop_task before you change any
// other part of it.`, with no `or remove it`. No route, request field, answer key or code moves,
// and no value table widens.
const planTaskWorkKeptContract = 20261218021824

func init() {
	registerEntry(contractEntry{id: planTaskWorkKeptContract, slug: "plan-task-work-kept"})
}
