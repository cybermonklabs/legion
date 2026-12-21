package api

// 20261212205340 lazy-plugin-relaunch: a release alone does not restart an adopted
// process. The daemon serves its ordinary work and calls on its recorded contract.
// Only a task with a minimum plugin contract can require a replacement, and an
// existing registration at or above that minimum is sufficient. The daemon does
// not interrupt a turn, or send marked work to a process below the minimum.
//
// If a launch for marked work registers below its minimum, registration is
// refused with 409 and the work stays owed. A repeated registration by an
// adopted process does not request a replacement by itself.
//
// `claimsToRefresh` in `GET /legion/v1/state` counts ready claims that hold work
// requiring a higher plugin contract and are eligible for the refresh lane.
// No wire shape or API floor changes.
const lazyPluginRelaunchContract = 20261212205340

func init() {
	registerEntry(contractEntry{id: lazyPluginRelaunchContract, slug: "lazy-plugin-relaunch"})
}
