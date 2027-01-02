package api

// 20270102050859 relay-supplied-plan-architect: register_plan (`POST /legion/v1/plans/register`) of a supplied
// plan that no planning attempt holds now relays the redeemed architect's session to Dispatch, as it already did for
// a plan under a planning attempt. Dispatch records that session as the verified selector of the plan's
// plan.recorded event in its authorized event log, and refuses the selection when the issue, or an issue above it in
// its project, has a proven current architect and the session is none of them; the daemon answers that refusal as it
// answers other Dispatch refusals of the plan write. No route, request field or answer key moves;
// TestRegisterTaskPlanRelaysTheRedeemedArchitectWithoutAnAttempt and
// TestRegisterTaskPlanRelaysTheRedeemedArchitectSession hold it. Why: a reader of the event log can then tell which
// architect selected a supplied plan before its first task starts, where the daemon is the writer.
const relaySuppliedPlanArchitectContract = 20270102050859

func init() {
	registerEntry(contractEntry{id: relaySuppliedPlanArchitectContract, slug: "relay-supplied-plan-architect"})
}
