package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/issues/{key}/artifacts/{slug}/edits",
	Auth:    authAny,
	Description: "Apply edit ops with an optional optimistic-concurrency precondition to an issue document, by slug or unambiguous filename. On an issue Legion runs, an edit of its spec or Verification document by a session that is no person and no architect of the issue or of an issue above it is 403 DOCUMENT_WRITER_NOT_ARCHITECT." +
		" If a concurrent browser deletion removes the edit before Dispatch renders the version, the whole " +
		"batch returns 409 EDIT_LOST_TO_CONCURRENT_CHANGE and writes nothing. If Dispatch detects the loss " +
		"after commit when it publishes the edit, the batch returns 200 with the lost operation indexes in " +
		"lost_ops.",
	Handler:    (*server).editArtifact,
	Successor:  deletedFor(http.MethodPost, "/artifacts/{id}/edits"),
	WriteClass: scopeProject,
	Shape: routeShape{
		Status: http.StatusOK, Response: editArtifactResponse{}, Request: editArtifactInput{}, Advice: writeAdvice{},
		Refusals: []routeAnswer{
			{Status: http.StatusConflict, Body: editPreconditionError{}},
			{Status: http.StatusConflict, Body: editLostError{}},
			{Status: http.StatusConflict, Body: ambiguousTargetError{}},
		},
	},
})
