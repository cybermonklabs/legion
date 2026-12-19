package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/specsource"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/projects/{key}/spec-sources",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightPath,
	Description: "A project's spec sources, the repositories whose approved spec of The Spec it holds, by repository; [] when it names none, 404 for a project that does not exist.",
	Handler:     (*server).listProjectSpecSources,
	// No Successor: a merge on main adds this route after /api/v2's freeze, and it awaits its
	// /api/v2 route (testdata/v1-awaiting-v2-routes.txt), so its answers link GET /api/v2.
	Read:  readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape: routeShape{Status: http.StatusOK, Response: []specsource.SpecSource{}},
})
