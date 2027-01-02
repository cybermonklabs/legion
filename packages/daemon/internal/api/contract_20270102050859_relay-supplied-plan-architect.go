package api

// 20270102050859 relay-supplied-plan-architect: register_plan (`POST /legion/v1/plans/register`) of a supplied
// plan that no planning attempt holds now relays the redeemed architect's session to Dispatch, as it already did for
// a plan under a planning attempt. Dispatch records that session as the verified selector of the plan's
// plan.recorded event in its authorized event log only when the session is the architect that owns the plan and the
// submitted tasks are the tasks Dispatch reads from the document version, as it reads them for tasks_from_document. The
// owner is the daemon-proven current architect of the nearest issue that runs, counting the issue itself and then
// each issue above it in its project. With no such architect, or with other tasks, the plan is selected with no
// selector. Dispatch refuses the selection with 403 when an owner exists
// and the session is not it, or when the owner is above an issue that is closed, and the daemon answers that 403 on
// a task-plan registration with 502 DISPATCH_UNAVAILABLE. Before it relays the plan of an issue that it has not
// recorded, the daemon finds the architect that owns it by the rule it applies to a recorded issue, starting at the
// nearest recorded issue above it in Dispatch, and answers 403 ISSUE_NOT_OWNED, naming that architect's issue, when
// the grant is not that architect. No route, request field or answer key moves;
// TestRegisterTaskPlanRelaysTheRedeemedArchitectWithoutAnAttempt, TestRegisterTaskPlanRelaysTheRedeemedArchitectSession
// and TestAPlanOfAnUnrecordedIssueBelongsToTheNearestRunningArchitect hold it. Why: a reader of the event log can then
// tell which architect selected a supplied plan before its first task starts, where the daemon is the writer.
const relaySuppliedPlanArchitectContract = 20270102050859

func init() {
	registerEntry(contractEntry{id: relaySuppliedPlanArchitectContract, slug: "relay-supplied-plan-architect"})
}
