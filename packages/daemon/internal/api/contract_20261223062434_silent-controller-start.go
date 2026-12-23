package api

// 20261223062434 silent-controller-start: the CLI no longer supplies
// LEGION_CONTROLLER_START_MESSAGE, and the daemon sends no task on controller ready.
// Older controller plug-ins still require the variable for terminal claims. The
// contract check refuses that pair before the CLI mints a replacement capability.
const silentControllerStartContract = 20261223062434

func init() {
	registerEntry(contractEntry{id: silentControllerStartContract, slug: "silent-controller-start"})
}
