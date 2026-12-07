package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/artifacts/{id}/_test/deferred-write-faults/{fault}",
	Auth:        authAny,
	Description: "Test hook: leave one step of the typed-node pass out of the document's next write on this process that leaves its blocks to the block-index reconciliation (drop-authored-pass, omit-ancestors, keep-removed, keep-gone-pointers), which takes the fault; or, with reconcile-stray-serves, have this process's next block-index pass of the document also state a serves from its first paragraph to its first requirement, with its block_refs row.",
	Handler:     (*server).armDeferredWriteFault,
	TestHook:    true,
	WriteClass:  scopeProject,
	ID:          &idRoute{Reason: "a test hook's document id, naming a document whose next deferred write this process runs"},
	Shape:       routeShape{Status: http.StatusNoContent},
})
