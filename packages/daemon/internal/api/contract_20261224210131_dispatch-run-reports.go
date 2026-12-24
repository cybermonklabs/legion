package api

// 20261224210131 dispatch-run-reports: a bound task's prompt names its exact run and launch.
// Plugins below this entry get no binding and complete through the daemon's existing route.
const dispatchRunReportsContract = 20261224210131

func DaemonAPIDispatchRunReports() int { return entryNumber(dispatchRunReportsContract) }

func init() {
	registerEntry(contractEntry{id: dispatchRunReportsContract, slug: "dispatch-run-reports"})
}
