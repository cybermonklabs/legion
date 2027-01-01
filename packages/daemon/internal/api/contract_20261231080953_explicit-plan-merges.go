package api

// 20261231080953 explicit-plan-merges: POST /legion/v1/plans/register returns
// plan.merge_mode when the selected task plan declares its merge tasks explicitly.
// Each merge task returns merge_of, the slug of the task it delivers.
// Earlier contracts keep the prior registration response shape.
const explicitPlanMergesContract = 20261231080953

func init() {
	registerEntry(contractEntry{id: explicitPlanMergesContract, slug: "explicit-plan-merges"})
}
