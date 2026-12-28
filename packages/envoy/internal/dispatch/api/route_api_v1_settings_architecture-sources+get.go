package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/settings/architecture-sources",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightUntilPrivate,
	Description: "List every project's architecture sources, by project and then in the order each project added them.",
	Handler:     (*server).listArchitectureSources,
	Successor:   deletedFor(http.MethodGet, "/projects/{key}/architecture-sources").whenNone("/projects"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: []model.ArchitectureSource{}},
})
