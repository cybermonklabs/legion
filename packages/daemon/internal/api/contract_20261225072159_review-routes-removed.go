package api

// 20261225072159 review-routes-removed: `POST /legion/v1/reviews/submit` (submit_review) and
// `POST /legion/v1/reviews/assign` (assign_review) answer older plugins with 410 ROUTE_REMOVED.
// Neither reads a body, reads or writes GitHub, applies a fact or has a success answer. The daemon
// posts no review: a reviewer posts its own review on the pull request and gives its verdict in its
// report, which Dispatch records; a reviewer reviews the revision its Dispatch task names, so no
// architect assigns one a pull request. Earlier contracts' request records remain readable. The
// removal changes no key or value of another route.
const reviewRoutesRemovedContract = 20261225072159

func init() {
	registerEntry(contractEntry{
		id: reviewRoutesRemovedContract, slug: "review-routes-removed",
		removedRoutes: map[string]int{
			"POST /legion/v1/reviews/submit": reviewRoutesRemovedContract,
			"POST /legion/v1/reviews/assign": reviewRoutesRemovedContract,
		},
	})
}
