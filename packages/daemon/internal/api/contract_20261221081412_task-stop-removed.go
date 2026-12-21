package api

// 20261221081412 task-stop-removed: Legion stops no single task of a plan. To stop an issue's
// work, a person or the project's controller moves the issue to backlog in Dispatch or removes its
// `legion` label, and the issue's tree stops; `todo` brings back the same recorded run. Against the
// last released contract this entry changes two things.
//
// `POST /legion/v1/tasks/stop` is removed. It answers every call `410 ROUTE_REMOVED` without
// reading the body and changes nothing (removedTaskStopRoute).
//
// A task of `GET /legion/v1/state` and of the issue record (`issues.*.tasks.*`, `tasks.*`) loses
// `stoppedReason`. Every reader since tasksContract takes the key as optional, so no caller is
// served it down (contract_shapes_test's optionalKeysNoLongerWritten).
//
// The entry takes values out of what the daemon sends and adds none: no answer serves the hold
// reason `task-stopped` or the held word `task_stopped`. Each stays a recorded value of its field,
// because a value, once a contract admits it, stays admitted, so every reader, this release's and
// an older one, still parses an older daemon's answer that carries it.
const taskStopRemovedContract = 20261221081412

func init() {
	registerEntry(contractEntry{id: taskStopRemovedContract, slug: "task-stop-removed",
		removedRoutes: map[string]int{"POST /legion/v1/tasks/stop": taskStopRemovedContract}})
}
