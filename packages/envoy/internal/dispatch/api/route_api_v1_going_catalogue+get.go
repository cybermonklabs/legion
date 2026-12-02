package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     goingCataloguePath,
	Caller:      callerRule{Kind: callerSignedIn},
	Description: goingCatalogueDescription(),
	Handler:     (*server).getGoingCatalogue,
	Successor:   successorIs(http.MethodGet, "/going-actions"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: goingCatalogueBody{}},
})
