package api

// 20270101221728 cancel-last-task: register_plan accepts an amendment that removes the
// last task of the selected owner plan when the architect gives its cancellation reason.
// Dispatch verifies any required archive, keeps the task history and agreed checks, and
// returns an empty task list. The reply uses the existing response shape.
const cancelLastTaskContract = 20270101221728

func init() {
	registerEntry(contractEntry{id: cancelLastTaskContract, slug: "cancel-last-task"})
}
