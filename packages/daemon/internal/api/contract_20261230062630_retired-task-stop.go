package api

// 20261230062630 retired-task-stop: `POST /legion/v1/tasks/stop` answers older clients with
// 410 ROUTE_REMOVED. It directs callers to cancel an individual task in the plan or to have
// an authorized person move the issue to Backlog in Dispatch to stop the issue.
// Earlier contracts retain the request and success shapes.
const retiredTaskStopContract = 20261230062630

func init() {
	registerEntry(contractEntry{
		id: retiredTaskStopContract, slug: "retired-task-stop",
		removedRoutes: map[string]int{"POST /legion/v1/tasks/stop": retiredTaskStopContract},
	})
}
