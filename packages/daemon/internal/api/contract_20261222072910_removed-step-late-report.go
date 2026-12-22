package api

// 20261222072910 removed-step-late-report: `POST /legion/v1/handoff/complete` refuses `409
// HANDOFF_NOT_CURRENT_PHASE` ("the <role> does not run phase <phase> of <issue>; this completion
// changed nothing") for a late completion by a role other than the architect, of the run of a step
// a later plan version took off its task's line, of a phase other than the one the task stands in,
// where the entry the claim serves and the role's newest entry are both set and differ and the role
// runs no step at the phase the task stands in. The route gives this answer after the key's replay
// (`HANDOFF_ALREADY_RECORDED`) and the finished task's refusal, and before it reads GitHub, writes
// the completion's handoff record to Dispatch or records anything, so the key stays unspent. Where
// the role's newest entry is a run of a task a plan version deleted, this answer was `200`, the
// completion taken on its own task's row; elsewhere the workflow core gave the same refusal, after
// the route had written the handoff record, which it no longer writes. Why: the plan no longer holds
// the step and the role works a later entry, so the completion is of a phase the role no longer
// works; the route reads the role's runs of every task, a deleted task's among them, which the
// workflow core does not load. No route, request, key, code or response shape moves.
const removedStepLateReportContract = 20261222072910

func init() {
	registerEntry(contractEntry{id: removedStepLateReportContract, slug: "removed-step-late-report"})
}
