package api

// 20261228084415 retired-status-routes: the daemon no longer writes an issue's status for a caller
// through `POST /legion/v1/issues/status` (set_status), `POST /legion/v1/waves/release`
// (release_children) or `POST /legion/v1/children/rerun` (rerun_child). Each answers 410
// ROUTE_REMOVED with what to do instead, as the removed child and retry routes do: the caller
// writes the status in Dispatch under its own authority. They read no body, apply no fact and have
// no success answer. Earlier contracts' request records remain readable. The removal changes no key
// or value of another route.
const retiredStatusRoutesContract = 20261228084415

func init() {
	registerEntry(contractEntry{
		id: retiredStatusRoutesContract, slug: "retired-status-routes",
		removedRoutes: map[string]int{
			"POST /legion/v1/children/rerun": retiredStatusRoutesContract,
			"POST /legion/v1/issues/status":  retiredStatusRoutesContract,
			"POST /legion/v1/waves/release":  retiredStatusRoutesContract,
		},
	})
}
