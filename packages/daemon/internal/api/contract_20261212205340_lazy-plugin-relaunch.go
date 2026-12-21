package api

// 20261212205340 lazy-plugin-relaunch: a release alone does not restart an adopted
// process. The daemon serves its calls on the recorded contract, including ready
// for an adopted registration and calls from the managed controller. A task that
// still needs delivery can move the claim to the current plugin without cutting
// a running turn. Finishing a turn with no remaining work does not restart it.
//
// The first registration of a launch on an older contract can still be refused
// with 409 and replaced. Retrying a registration for an adopted process does not
// raise a replacement by itself.
//
// `claimsToRefresh` in `GET /legion/v1/state` counts stale claims that reached
// ready and hold work. No wire shape or API floor changes.
const lazyPluginRelaunchContract = 20261212205340

func init() {
	registerEntry(contractEntry{id: lazyPluginRelaunchContract, slug: "lazy-plugin-relaunch"})
}
