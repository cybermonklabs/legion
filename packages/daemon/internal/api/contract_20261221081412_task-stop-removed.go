package api

const taskStopRemovedContract = 20261221081412

func init() {
	registerEntry(contractEntry{id: taskStopRemovedContract, slug: "task-stop-removed",
		removedRoutes: map[string]int{"POST /legion/v1/tasks/stop": taskStopRemovedContract}})
}
