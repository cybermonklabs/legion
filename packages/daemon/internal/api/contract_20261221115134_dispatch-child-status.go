package api

// 20261221115134 dispatch-child-status: issue status writes go directly to Dispatch under the
// caller's session authority. The three routes that wrote a status for their caller answer every
// call with the removed route's refusal (removedRoute), as the park route has since 205. The
// daemon's completion writes are unchanged.
// This reverses the plan-before-adoption rule in entry 20261219151642, which let
// register_plan take a plan for a parked tree's member before its move applied.
// For an issue the daemon already records, register_plan uses its committed tree.
const dispatchChildStatusContract = 20261221115134

func init() {
	registerEntry(contractEntry{
		id:   dispatchChildStatusContract,
		slug: "dispatch-child-status",
		removedRoutes: map[string]int{
			"POST /legion/v1/issues/status":  dispatchChildStatusContract,
			"POST /legion/v1/waves/release":  dispatchChildStatusContract,
			"POST /legion/v1/children/rerun": dispatchChildStatusContract,
		},
	})
}
