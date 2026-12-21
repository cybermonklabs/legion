package api

import (
	"net/http"

	"github.com/sjawhar/envoy/commitid"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/projects/{key}/results",
	Auth:        authAny,
	Description: "Lists the stored spec check results for ?commit= (" + commitid.Words + ", else 400 INVALID_QUERY), filtered by ?check= when given. The response is {results}, newest first by seq. Results-only credentials cannot list results.",
	Handler:     (*server).listSpecCheckResults,
	// No Successor: a merge on main added this route after /api/v2's freeze, and it awaits its
	// /api/v2 route (testdata/v1-awaiting-v2-routes.txt), so its answers link GET /api/v2.

	Read: readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape: routeShape{
		Status: http.StatusOK, Response: specCheckResults{}, Params: specCheckResultsQuery{},
	},
})
