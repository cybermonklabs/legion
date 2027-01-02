package api

// 20270102050859 relay-supplied-plan-architect: register_plan (`POST /legion/v1/plans/register`) of a supplied
// plan that no planning attempt holds now relays the redeemed architect's session to Dispatch, as it already did for
// a plan under a planning attempt. Dispatch records that session as the verified selector of the plan's
// plan.recorded event in its authorized event log only when the session is the architect that owns the plan (the
// proven current architect of the nearest issue that runs: the issue itself or, while the issue is open, an issue
// above it in its project) and the submitted tasks are the tasks Dispatch reads from the document version, as it reads
// them for tasks_from_document; with no such architect, or with other tasks,
// the plan is selected with no selector. Dispatch refuses the selection with 403 when an owning architect exists and
// the session is not it, and the daemon answers that refusal of a first version with 502 DISPATCH_UNAVAILABLE, as it
// answers other Dispatch refusals of the plan write. No route, request field or answer key moves;
// TestRegisterTaskPlanRelaysTheRedeemedArchitectWithoutAnAttempt and
// TestRegisterTaskPlanRelaysTheRedeemedArchitectSession hold it. Why: a reader of the event log can then tell which
// architect selected a supplied plan before its first task starts, where the daemon is the writer.
const relaySuppliedPlanArchitectContract = 20270102050859

func init() {
	registerEntry(contractEntry{id: relaySuppliedPlanArchitectContract, slug: "relay-supplied-plan-architect"})
}
