package api

// 20261215172907 stop-task-removed: Legion stops no single task of a plan any more. To stop an
// issue's work, a person or the controller moves the issue to backlog or takes its Legion label
// off. So the owner's `stop_task`, `POST /legion/v1/tasks/stop` (version.go's 219), is a removed
// route: it reads no body, changes nothing and answers `410 ROUTE_REMOVED` with what to do instead
// (removedStopTaskRoute), so the empty object it answered is served to it no more. A plugin from
// PluginFloor up to below this entry still offers `stop_task`, and its call gets that refusal.
// No answer serves `task-stopped` as an issue's `holdReason` again, nor `task_stopped` as the
// `reason` of an `admission.held` row, since no task stops and so none holds its issue; the readers
// of older contracts still admit both words, so their domains stay as recorded. No answer refuses
// `409 TASK_STOPPED` either, and the refusals stop_task alone answered go with its route. Each
// refusal's shape is the one every refusal has. No pod reads the route, so DaemonAPIFloor does not
// move.
const stopTaskRemovedContract = 20261215172907

func init() {
	registerEntry(contractEntry{id: stopTaskRemovedContract, slug: "stop-task-removed",
		removedRoutes: map[string]int{"POST /legion/v1/tasks/stop": stopTaskRemovedContract}})
}
