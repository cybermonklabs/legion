package api

// 20261230062630 retired-task-stop: `POST /legion/v1/tasks/stop` answers older clients with
// 410 ROUTE_REMOVED for an issue of every plan group, the `default` group that 20261230180105
// answers 409 PLAN_NOT_TAKEN among them. It directs callers to cancel an individual task of a
// task-form plan in the plan's next version, or to have an authorized person move the issue to
// Backlog in Dispatch to stop a plan with ordered steps or the whole issue.
// Earlier contracts retain the request and success shapes.
const retiredTaskStopContract = 20261230062630

func init() {
	registerEntry(contractEntry{
		id: retiredTaskStopContract, slug: "retired-task-stop",
		removedRoutes: map[string]int{"POST /legion/v1/tasks/stop": retiredTaskStopContract},
	})
}
