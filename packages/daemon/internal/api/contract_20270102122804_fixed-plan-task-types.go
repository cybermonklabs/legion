package api

// 20270102122804 fixed-plan-task-types: register_plan takes a version of the selected plan of a
// `default` or `owner-alone` issue that changes only the text of its work task, and answers
// `200` where it answered `409 PLAN_REFUSED`. A task that keeps its id and role keeps the type
// that the selected plan records for it, so the untyped acceptance of an `owner-alone` plan no
// longer reads as the `review` type of the built-in acceptance role. Where that task has no
// prerequisites, it also keeps the recorded form of its empty needs list, omitted or empty. A
// version that changes how a task runs, or adds or removes a task, is still answered
// `409 PLAN_REFUSED`. No route, request field or answer key moves.
const fixedPlanTaskTypesContract = 20270102122804

func init() {
	registerEntry(contractEntry{id: fixedPlanTaskTypesContract, slug: "fixed-plan-task-types"})
}
