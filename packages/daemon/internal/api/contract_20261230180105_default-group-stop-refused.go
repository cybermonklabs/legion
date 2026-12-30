package api

// 20261230180105 default-group-stop-refused: `POST /legion/v1/tasks/stop` answers `409
// PLAN_NOT_TAKEN` again, with intake.TaskNotStopped's sentence, for a task of a recorded issue that
// an experiment drew into an arm whose `plan` is `default`, where Dispatch holds the issue's tasks:
// that path closed the task's release and answered `200 {}`. The route reads the issue's
// experiment group before it closes the release, and a read that fails answers `500
// RECORD_UNAVAILABLE`. A task of an issue of `owner`, of `owner-alone` or of no experiment stops as
// before. On the same path, `POST /legion/v1/plans/register` answers a version of such an issue's
// plan that changes more than the text of its work task with `409 PLAN_REFUSED` and Dispatch's
// reason, not the `409 PLAN_NOT_TAKEN` that entry 220 and running-step name for it. No route,
// request field or answer key moves; TestStopTaskOfAnIssueThatRunsTheDefaultStepsClosesNothing
// holds the stop. Why: entry 220 promises the stop's refusal, and the path that moved the
// scheduling to Dispatch tasks dropped it with no stated reason.
const defaultGroupStopRefusedContract = 20261230180105

func init() {
	registerEntry(contractEntry{id: defaultGroupStopRefusedContract, slug: "default-group-stop-refused"})
}
