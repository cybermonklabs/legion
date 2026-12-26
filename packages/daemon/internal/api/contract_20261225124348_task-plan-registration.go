package api

// 20261225124348 task-plan-registration: register_plan returns the selected task's
// role, agent and model when the caller knows how to display task-form plans.
const taskPlanRegistrationContract = 20261225124348

func init() {
	registerEntry(contractEntry{id: taskPlanRegistrationContract, slug: "task-plan-registration"})
}
