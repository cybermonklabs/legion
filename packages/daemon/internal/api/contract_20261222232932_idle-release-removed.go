package api

const idleReleaseRemovedContract = 20261222232932

func init() {
	registerEntry(contractEntry{id: idleReleaseRemovedContract, slug: "idle-release-removed",
		removedRoutes: map[string]int{"POST /legion/v1/claims/release-records": idleReleaseRemovedContract}})
}
