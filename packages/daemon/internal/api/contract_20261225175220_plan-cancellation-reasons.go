package api

// 20261225175220 plan-cancellation-reasons: POST /legion/v1/plans/register accepts
// optional cancellations, with a task and reason for each task removed by the plan.
// Dispatch records the reasons with the selected plan. Existing requests can omit the list.
const planCancellationReasonsContract = 20261225175220

func init() {
	registerEntry(contractEntry{id: planCancellationReasonsContract, slug: "plan-cancellation-reasons"})
}
