package api

// 20261130093045 owner-acts-task: `POST /legion/v1/signoff` (`api.SignOffRequest`, `sign_off`),
// `POST /legion/v1/phase/backward` (`api.PhaseBackwardRequest`, `request_backward_move`), and
// `POST /legion/v1/phase/retry` (`api.PhaseRetryRequest`, `retry_or_escalate`) each gain an
// optional `task` field naming the task of the issue's plan the act is of. Why: when an issue's
// plan runs several tasks concurrently, more than one task can stand at the owner's acceptance or
// be held after a failed claim at the same time, so the owner must be able to name which task it
// signs off, moves back, retries or escalates, and each act must move that task alone.
//
// For `sign_off` and an architect's `request_backward_move` (at `accepting`), and for
// `retry_or_escalate` (at `held`), a request that names no `task` acts on the one task standing at
// that act, and is refused `409 TASK_REQUIRED` naming those tasks when two or more stand there; a
// request that names a task not standing at that act (or absent from the plan) is refused
// `409 TASK_NOT_AT_PHASE` naming where it stands; each refusal records nothing. A phase worker's
// `request_backward_move` acts on the task of the step its claim's agent runs, read from the
// record, and a `task` it names must be that one (`400 TASK_NOT_GRANTS`). An issue with no plan
// rows holds no task: each of these requests that names a `task` there, a phase worker's
// `request_backward_move` among them, is refused `409 TASK_NOT_AT_PHASE`, saying the issue has no
// plan of tasks, and records nothing; one that names none acts on the issue as before.
//
// This entry also records the completion changes of the same part: a completion's event key on
// `POST /legion/v1/handoff/complete` names the completing task, and the wording of
// `HANDOFF_ALREADY_RECORDED` now names that task. The route answers
// `409 HANDOFF_NOT_CURRENT_PHASE`, before any fact and so recording nothing, to a completion of a
// task of a plan of several tasks that is done, or that left the workflow, while its issue runs its
// other tasks, in words that name the task and say it is done or left the workflow
// (`finishedTaskCompletion`). It answers the same code, before any fact and so recording nothing,
// to a completion of no task of the plan (its agent works no running step, and neither the latest
// phases row that names its claim nor the task that merges gives a task of the plan), saying that
// the role's agent runs no step of any task of the plan, so the completion completes no phase
// (`intake.NoStepOfPlan`), and the workflow's handoff refuses such a completion the same way on
// its own read of the record, moving no task.
//
// A request with no `task` is byte for byte the request of the release before (`omitempty`), so a
// plugin built before this entry speaks to this daemon as it always has while at most one task
// stands at the act; `readBody` refuses unknown fields, so a plugin that sends `task` requires a
// daemon at or above this entry. No answer shape, key path, domain value or table row moves.
const ownerActsTaskContract = 20261130093045

func init() {
	registerEntry(contractEntry{id: ownerActsTaskContract, slug: "owner-acts-task"})
}
