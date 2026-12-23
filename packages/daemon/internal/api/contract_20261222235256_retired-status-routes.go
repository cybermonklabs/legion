package api

// 20261222235256 retired-status-routes: the daemon no longer writes issue status for callers
// through issues/status, waves/release, or children/rerun. Callers write status directly in
// Dispatch under their own authority; the three unregistered paths return the ordinary 404.
const retiredStatusRoutesContract = 20261222235256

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
