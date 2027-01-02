package api

// 20270102050859 relay-supplied-plan-architect: register_plan (`POST /legion/v1/plans/register`) of a supplied
// plan that no planning attempt holds now relays the redeemed architect's session to Dispatch, as it already did for
// a plan under a planning attempt. Dispatch records that session as the verified selector of the plan's
// plan.recorded event in its authorized event log only when the session is the architect that owns the plan and the
// submitted tasks are the tasks Dispatch reads from the document version, as it reads them for tasks_from_document. The
// owner is the daemon-proven current architect of the nearest issue that runs, counting the issue itself and then
// each issue above it in its project. With no such architect, or with other tasks, the plan is selected with no
// selector. Dispatch refuses the selection with 403 when an owner exists
// and the session is not it, or when the owner is above an issue that is closed; under a planning attempt it refuses
// with 403 when the session is not the plan holder's current architect, for example after Dispatch replaced it. A
// task-plan registration relays the architect's session with or without a planning attempt, and the daemon answers a
// 403 RUN_REPORT_FORBIDDEN of Dispatch to any of them with Dispatch's status, code and message, where it answered 502
// DISPATCH_UNAVAILABLE before. It answers any other 403 of Dispatch, such as one for its own credential, with 502
// DISPATCH_UNAVAILABLE as before; a text edit still passes on every 403. Dispatch alone decides which architect owns
// the plan of an issue that the daemon has not recorded. No route, request field or answer key moves;
// TestRegisterTaskPlanRelaysTheRedeemedArchitectWithoutAnAttempt, TestRegisterTaskPlanRelaysTheRedeemedArchitectSession
// and TestDispatchsRefusalOfTheRelayedArchitectAnswersAsA403 hold it. Why: a reader of the event log can then
// tell which architect selected a supplied plan before its first task starts, where the daemon is the writer.
const relaySuppliedPlanArchitectContract = 20270102050859

func init() {
	registerEntry(contractEntry{id: relaySuppliedPlanArchitectContract, slug: "relay-supplied-plan-architect"})
}
