package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/settings/architecture-sources",
	Auth:        authAny,
	Sight:       sightFiltered,
	Description: "List the architecture sources of every project the caller sees, by project and then in the order each project added them.",
	Handler:     (*server).listArchitectureSources,
	Successor:   deletedFor(http.MethodGet, "/projects/{key}/architecture-sources").whenNone("/projects"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: []model.ArchitectureSource{}},
})
