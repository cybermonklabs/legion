package api

// 20261222171432 lazy-plugin-relaunch: a release alone does not restart an adopted
// process. The daemon serves its ordinary work and calls on its recorded contract.
// Only a task with a minimum plugin contract can require a replacement, and an
// existing registration at or above that minimum is sufficient. The daemon does
// not interrupt a turn, or send marked work to a process below the minimum.
//
// A registration below a work's minimum is accepted, a launch's included, and keeps its
// recorded contract. The work relaunches the process once onto the current plugin; a relaunched
// process that still registers below the minimum is not relaunched again for that work, and the
// work stays owed. A repeated registration by an adopted process requests no replacement.
//
// `claimsToRefresh` in `GET /legion/v1/state` counts ready claims that hold work
// requiring a higher plugin contract and are eligible for the refresh lane.
// No wire shape or API floor changes.
const lazyPluginRelaunchContract = 20261222171432

func init() {
	registerEntry(contractEntry{id: lazyPluginRelaunchContract, slug: "lazy-plugin-relaunch"})
}
