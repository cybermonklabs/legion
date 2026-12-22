package api

import "net/http"

// The review round takes only pull requests a run of the plan names. The old route
// stays registered so older plugins can distinguish removal from an unknown route.
const removeReviewAssignmentContract = 20261222081653

func init() {
	registerEntry(contractEntry{
		id: removeReviewAssignmentContract, slug: "remove-review-assignment",
		removedRoutes: map[string]int{"POST /legion/v1/reviews/assign": removeReviewAssignmentContract},
	})
}

func (s *server) removedReviewRoute(w http.ResponseWriter, r *http.Request) {
	s.writeFailure(w, r, http.StatusGone, "ROUTE_REMOVED", "This route is removed. Legion reviews linked pull requests only when a run of the issue's plan names them.")
}
