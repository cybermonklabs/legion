package api

// setRouteStatusBeforeSummaries sets the hook that runs in each /api/v2 route_status read between
// its candidates and its page's summaries (serverIssueListState.routeStatusBeforeSummaries), a
// field that no server a deployment builds sets; nil takes it away.
func setRouteStatusBeforeSummaries(served *server, hook func()) {
	served.routeStatusBeforeSummaries = hook
}
