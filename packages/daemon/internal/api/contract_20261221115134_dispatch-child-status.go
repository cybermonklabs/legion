package api

// 20261221115134 dispatch-child-status: issue status writes go directly to Dispatch under the
// caller's session authority. The three routes that wrote a status for their caller answer every
// call with the removed route's refusal (removedRoute), as the park route has since 205. The
// daemon's completion writes are unchanged.
// It reverses the plan-before-adoption rule of entry 20261219151642, which let register_plan take
// a plan, at generation 0, for a parked tree's member that the architect's release_children would
// adopt, so that the first step the release started ran on that plan. With release_children
// removed, no release adopts a member: Dispatch's parent link moves it, with its records and its
// plan, and starts none of its work. A plan given before that move would wait for a first step
// that nothing starts, so register_plan takes the plan of a recorded issue only from an architect
// of its committed tree, and refuses an architect of another tree 403 ISSUE_OUTSIDE_TREE until
// the link applies.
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
