package api

// 20270101070937 launcher-readiness: the launcher of an issue pod answers GET /readyz on port 8170,
// with 200 while it can take an order for each of its roles. The daemon gives each issue pod a
// readiness probe on that route, and ends a pod whose launcher does not answer it in the time
// that a start has. A worker image of an earlier contract has no such route, so the daemon
// would end its pods while they work.
const launcherReadinessContract = 20270101070937

func init() {
	registerEntry(contractEntry{id: launcherReadinessContract, slug: "launcher-readiness"})
}
