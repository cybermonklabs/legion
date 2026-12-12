package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/artifacts/{id}/_test/owed-version-faults/{fault}",
	Auth:        authAny,
	Description: "Test hook: arm a fault on this process's writes of the document's next version and their payments of the block index its latest version owes: failed-payment (each pass that pays fails before its commit), paid-inside (the write pays inside its own transaction instead of before it) or gone-on (the write goes on over a pass that failed to pay). Faults armed for one document add up and stay armed until the process ends.",
	Handler:     (*server).armOwedVersionFault,
	TestHook:    true,
	WriteClass:  scopeProject,
	ID:          &idRoute{Reason: "a test hook's document id, naming a document whose next version writes this process runs"},
	Shape:       routeShape{Status: http.StatusNoContent},
})
