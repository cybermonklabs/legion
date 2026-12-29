package api

// 20261224210131 dispatch-run-reports: a bound task's prompt names its exact run and launch.
// Plugins below this entry get no binding and complete through the daemon's existing route.
// A committed task stop keeps its success body. If retirement in Dispatch needs a retry,
// Legion-Task-Stop-Warning names the pending work already queued by the daemon.
const dispatchRunReportsContract = 20261224210131

func DaemonAPIDispatchRunReports() int { return entryNumber(dispatchRunReportsContract) }

func init() {
	registerEntry(contractEntry{id: dispatchRunReportsContract, slug: "dispatch-run-reports"})
}
