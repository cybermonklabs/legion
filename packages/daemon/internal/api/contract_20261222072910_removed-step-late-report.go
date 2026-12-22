package api

// 20261222072910 removed-step-late-report: `POST /legion/v1/handoff/complete` changes its answer in
// three cases of a late completion of the run of a step a later plan version took off its task's
// line, of a phase other than the one the task stands in.
//   - By a role other than the architect, where the entry the claim serves and the role's newest
//     entry are both set and differ, the role runs no step at the phase the task stands in, and the
//     role's newest entry is a run of a task a plan version deleted: it was `200`, the completion
//     taken on its own task's row; it is now `409 HANDOFF_NOT_CURRENT_PHASE` ("the <role> does not
//     run phase <phase> of <issue>; this completion changed nothing").
//   - The same, where the role's newest run is a live task's run under another claim: it was `409
//     HANDOFF_NOT_THE_STEPS_WORKER`, given after the route wrote the completion's handoff record to
//     Dispatch; it is now `409 HANDOFF_NOT_CURRENT_PHASE`, given before that write.
//     In both cases the route answers after the key's replay (`HANDOFF_ALREADY_RECORDED`) and the
//     finished task's refusal, and before it reads GitHub, writes the handoff record or records
//     anything, so the key stays unspent.
//   - Where the claim serves entry 0 and the same claim starts the role's step on another task
//     between the route's read of the runs and the workflow core's apply: it was `200`, the completion
//     recorded on the other task's row; it is now `409 HANDOFF_NOT_CURRENT_PHASE`, the key spent and no
//     row written, after the handoff record is written as for every refusal the workflow core gives.
//
// Why: the plan no longer holds the step and the role works another run, so the completion is of a
// phase the role no longer works and belongs to no other task's row. The refusal codes and the
// request and response shapes exist already.
const removedStepLateReportContract = 20261222072910

func init() {
	registerEntry(contractEntry{id: removedStepLateReportContract, slug: "removed-step-late-report"})
}
