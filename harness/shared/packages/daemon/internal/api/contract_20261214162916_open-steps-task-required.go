package api

// 20261214162916 open-steps-task-required: `POST /legion/v1/signoff` (`sign_off`) and an
// architect's `POST /legion/v1/phase/backward` (`request_backward_move`) that name no `task` are
// refused `409 TASK_REQUIRED`, naming the tasks, where steps of two or more tasks of the issue run
// at the issue's generation (each has an open run), and record nothing. Entry 20261130093045
// (owner-acts-task) refused such a request only where two or more tasks stand at `accepting`; a
// request that names a task, and one on an issue where one task or none runs a step, is judged as
// that entry says. Why: the request names on its fact the open run its route read, which the
// workflow holds under the fact lock to the run of that run's task that stands then. With no task
// named, the run read was the issue's latest open run of any task, a guess, so the fence could
// hold another task's run rather than the run of the task the act moves.
//
// The refusal keeps its code and the shape every refusal has: no request shape, answer shape, key
// path, domain value or table row moves. An architect that names its task, as a plugin's tool
// passes it on, is answered as before.
const openStepsTaskRequiredContract = 20261214162916

func init() {
	registerEntry(contractEntry{id: openStepsTaskRequiredContract, slug: "open-steps-task-required"})
}
