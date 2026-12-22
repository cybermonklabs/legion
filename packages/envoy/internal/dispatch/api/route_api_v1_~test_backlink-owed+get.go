package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/_test/backlink-owed",
	Auth:        authAny,
	Sight:       sightDeployment,
	Description: "Test hook: whether this process's backlink count definition may still count ?issue= again for a write committed before the read: {owed: true} while the definition holds an issue mark of the issue or a queue row naming it, or while any raw mark waits in the shared inbox or any row in the definition's queue, whatever it names; {owed: false} otherwise.",
	Handler:     (*server).backlinkCountOwed,
	TestHook:    true,
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape: routeShape{
		Status: http.StatusOK, Response: backlinkOwedState{}, Params: backlinkOwedQuery{},
	},
})
