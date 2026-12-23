package api

// 20261222235256 retired-status-routes: the daemon no longer writes issue status for callers
// through issues/status, waves/release, or children/rerun. Callers write status directly in
// Dispatch under their own authority; the three unregistered paths return the ordinary 404.
// register_plan still takes a saved plan for a never-run root before it joins its new tree.
// An architect registering for a member of another closed or parked tree now gets 403
// ISSUE_OUTSIDE_TREE, because admission cannot adopt it. A recorded foreign root that
// Dispatch shows as done gets the same 403 in place of 409 ISSUE_ALREADY_RELEASED.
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
