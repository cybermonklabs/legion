package api

import "github.com/sjawhar/legion/daemon/internal/record"

// 20261214085204 stopped-task-holds-nothing: a stopped task is a state of its task, never a hold
// of its issue. The owner's `stop_task` (`POST /legion/v1/tasks/stop`), a failed step with no step
// before it of the type implementation to take the work back, and a step whose role the deployment
// no longer defines each stop the task where it stands: the issue's other tasks go on, and the
// issue stands where its tasks put it. So `GET /legion/v1/state` no longer serves an issue's
// `holdReason` as `task-stopped`, nor an `admission.held` row's `reason` as `task_stopped`; both
// stay admitted, as a value a contract once admitted does (answers.go's heldReasons). An
// issue whose tasks are each stopped, done or left, one of them stopped, keeps no admission slot,
// and its `admission.held` row reads the new word `tasks_stopped` (record.HeldTasksStopped) with
// no `heldBy`, which `LEGION_HELD_REASONS` names from this entry on. A caller below this entry
// knows no such word, and no older word means it, so the daemon serves that row's `reason` as
// `unclassified` with no `heldBy` (shaping.go's withoutUnadmittedHeldWords, 219's frozen row of
// `valueStrips`), and this entry adds no row of its own.
// A stopped task starts again only at its owner's later version of the plan that changes it: at
// the step where it stopped, matched by role, agent key and type, or at the earliest step that
// version added or altered before it, or, where the version removed that step, at the next step
// that stays; never at its first step only because it stopped. A person's `todo` on the root
// starts it nothing. `POST /legion/v1/phase/retry` no longer answers `409 TASK_STOPPED`: a retry or
// an escalation that names a stopped task is refused `409 TASK_NOT_AT_PHASE`, since nothing holds
// it, and one that names no task changes nothing where no task is held. An owner's `sign_off` or
// `request_backward_move` that names a stopped task, or names none where a stopped task alone
// stands at accepting, is refused `409 TASK_NOT_AT_PHASE` naming that task, where the second was
// refused `SIGNOFF_OUTSIDE_ACCEPTING` or `BACKWARD_REFUSED` before. A report of the step a stop
// ended is refused `409 TASK_STOPPED` as before. Each refusal's shape is the one every refusal
// has. No route, request or answer key is added or removed, so DaemonAPIFloor does not move.
const stoppedTaskHoldsNothingContract = 20261214085204

func init() {
	registerEntry(contractEntry{
		id: stoppedTaskHoldsNothingContract, slug: "stopped-task-holds-nothing",
		enumeratedValues: []enumeratedValues{
			{answer: AnswerState, keyPath: "admission.held.*.reason", values: []EnumeratedValue{
				{Value: string(record.HeldTasksStopped), Since: stoppedTaskHoldsNothingContract},
			}},
		},
	})
}
