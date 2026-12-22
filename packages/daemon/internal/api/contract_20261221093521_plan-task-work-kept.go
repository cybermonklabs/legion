package api

// 20261221093521 plan-task-work-kept: register_plan refuses 409 PLAN_REFUSED when a new plan
// omits a task with implementation work and has no recorded disposition for it. The refusal
// identifies the task and its recorded branch, pull request or runs. This includes unmerged work
// from an earlier run when registering a plan before the next first step.
// No route, request field, answer key, code or value table changes.
const planTaskWorkKeptContract = 20261221093521

func init() {
	registerEntry(contractEntry{id: planTaskWorkKeptContract, slug: "plan-task-work-kept"})
}
