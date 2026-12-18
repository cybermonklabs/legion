package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/projects/{key}/spec/{owner}/{repo}/comparison",
	Auth:        authAny,
	Description: "The comparison of the spec files of one commit pushed to a spec source of a project with the source's approved spec as it is now, by the commit (commit=<sha>) or by the pull request whose head Dispatch holds (pull_request=<number>): the branch the commit was first pushed to and the commit the change is compared from, whether it passes, each problem that stopped the comparison, each node in a text the approved spec never held with its file, line and rule, each approved node the files do not hold at its current text, each removed node they still hold, and each statement the change writes. Dispatch stores the files at each push of the repository; 404 SPEC_COMPARISON_NOT_FOUND for a commit it holds no push of, 404 PULL_REQUEST_NOT_FOUND for a pull request it holds no head of, 400 COMPARISON_INPUT for a read that names neither or both.",
	Handler:     (*server).getSpecComparison,
	// No Successor: a merge on main adds this route after /api/v2's freeze, and it awaits its
	// /api/v2 route (testdata/v1-awaiting-v2-routes.txt), so its answers link GET /api/v2.
	Read:  readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape: routeShape{Status: http.StatusOK, Response: model.SpecComparison{}, Params: specComparisonQuery{}},
})
