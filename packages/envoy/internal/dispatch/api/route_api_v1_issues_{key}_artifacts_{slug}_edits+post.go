package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/issues/{key}/artifacts/{slug}/edits",
	Auth:    authAny,
	Description: "Apply edit ops with an optional optimistic-concurrency precondition to an issue document, by slug or unambiguous filename. A batch that is not a person's own and drops or retypes the block of an answered ask is 409 ANSWERED_ASK_KEPT, an edit of a retired document, which only its slug finds, 409 DOCUMENT_RETIRED, and one of the issue's decisions document once it is retired 409 DECISIONS_ARE_NODES, as POST /api/v1/artifacts/{id}/edits answers them. On an issue Legion runs, an edit of its spec or Verification document by a session that is no person and no architect of the issue or of an issue above it is 403 DOCUMENT_WRITER_NOT_ARCHITECT. The answer's token and previous_token are the document's as the edit left it and found it, as on the edits route by id." +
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
