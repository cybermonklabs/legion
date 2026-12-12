package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/artifacts/{id}/_test/deferred-write-faults/{fault}",
	Auth:        authAny,
	Description: "Test hook: arm one fault for the document's next deferred write: drop-authored-pass, omit-ancestors, keep-removed, keep-gone-pointers, omit-node-type, omit-rank, omit-ancestor-rank or wrong-rank (a bad rank with a completeness claim). With reconcile-stray-serves, the next block-index pass instead states a serves absent from the version, with its block_refs row.",
	Handler:     (*server).armDeferredWriteFault,
	TestHook:    true,
	WriteClass:  scopeProject,
	ID:          &idRoute{Reason: "a test hook's document id, naming a document whose next deferred write this process runs"},
	Shape:       routeShape{Status: http.StatusNoContent},
})
