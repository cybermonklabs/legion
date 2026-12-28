package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/specsource"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/projects/{key}/spec-sources",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightPath,
	Description: "A project's spec sources, the repositories whose approved spec of The Spec it holds, by repository; [] when it names none, 404 for a project that does not exist.",
	Handler:     (*server).listProjectSpecSources,
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: []specsource.SpecSource{}},
})
