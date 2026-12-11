package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/specsource"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/projects/{key}/spec-sources",
	Auth:        authAny,
	Description: "A project's spec sources, the repositories whose approved spec of The Spec it holds, by repository; [] when it names none, 404 for a project that does not exist.",
	Handler:     (*server).listProjectSpecSources,
	Successor:   successorIs(http.MethodGet, "/projects/{key}/spec-sources"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: []specsource.SpecSource{}},
})
