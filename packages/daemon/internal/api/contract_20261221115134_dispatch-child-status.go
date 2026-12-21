package api

// 20261221115134 dispatch-child-status: issue status writes go directly to Dispatch under the
// caller's session authority. The three routes that wrote a status for their caller answer every
// call with the removed route's refusal (removedRoute), as the park route has since 205. The
// daemon's completion writes are unchanged.
// register_plan uses the committed tree of an issue the daemon already records, so an unprocessed
// Dispatch parent-link move grants no plan authority.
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
