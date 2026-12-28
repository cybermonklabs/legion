package api

// 20261226135426 task-form-plans-no-design-gate: `POST /legion/v1/plans/register` (`register_plan`)
// takes the plan's task form in its request and reads no Dispatch document. The request gains
// `tasks`, at least one, each task's `id`, `role` and `needs` and, where the plan's block names
// them, its `type`, `agent`, `model`, `attests`, `workspace`, `merges`, `pullRequest` and `issue`,
// and `roles`, each role a `plan_role` block of the plan defines with its `name`, `type`, `model`
// and `prompt`. A request without tasks is `400 INVALID_TASKS`. The daemon resolves each task's
// type and model and selects the task form in Dispatch with the document's id and version, and
// Dispatch refuses a task that differs from the same task's block in its copy of that version,
// naming the task, the field, both values and the version, which register_plan answers
// `409 PLAN_REFUSED`.
// The answer keeps each task's `role`, `agent` and `model` from task-plan-registration and its
// `needs` from several-tasks. This entry drops `steps` and `running`. Below this entry,
// `steps` holds the task's role. At or above running-step, `running` names step 1 and its
// role if Dispatch shows the attempt running. Only callers at or above task-plan-registration
// receive the separate `role`, `agent` and `model` fields.
const taskFormPlansNoDesignGateContract = 20261226135426

func init() {
	registerEntry(contractEntry{
		id: taskFormPlansNoDesignGateContract, slug: "task-form-plans-no-design-gate",
	})
}
