package api

// 20261221111634 plan-step-fates: register_plan adds stepFates to each task with open or owed work.
// An entry names the selected position (place), the running or waiting role, and the state
// (running or waiting). A step whose start is still owed is waiting, not running. For an open
// attempt the role is the one that started it, even if the selected definition changed. Older
// callers still get running, which shows the act each task stands at.
const planStepFatesContract = 20261221111634

func init() {
	registerEntry(contractEntry{id: planStepFatesContract, slug: "plan-step-fates"})
}
