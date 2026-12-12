package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/projects/{key}/artifacts/{slug}/edits",
	Auth:    authAny,
	Description: "Apply edit ops with an optional optimistic-concurrency precondition to a project document, by slug or unambiguous filename. The answer's token and previous_token are the document's as the edit left it and found it, as on the edits route by id. A batch that is not a person's own and drops or retypes the block of an answered ask is 409 ANSWERED_ASK_KEPT, and an edit of a retired document, which only its slug finds, 409 DOCUMENT_RETIRED, as POST /api/v1/artifacts/{id}/edits answers them." +
		" If a concurrent browser deletion removes the edit before Dispatch renders the version, the whole " +
		"batch returns 409 EDIT_LOST_TO_CONCURRENT_CHANGE and writes nothing. If Dispatch detects the loss " +
		"after commit when it publishes the edit, the batch returns 200 with the lost operation indexes in " +
		"lost_ops.",
	Handler:    (*server).editArtifact,
	Successor:  deletedFor(http.MethodPost, "/artifacts/{id}/edits"),
	WriteClass: scopeProject,
	Shape: routeShape{
		Status: http.StatusOK, Response: editArtifactResponse{}, Request: editArtifactInput{},
		// A project document has no issue state to report (artifacts.go, the withRawAdvice arm).
		Advice: documentWriteAdvice{},
		Refusals: []routeAnswer{
			{Status: http.StatusConflict, Body: editPreconditionError{}},
			{Status: http.StatusConflict, Body: editLostError{}},
			{Status: http.StatusConflict, Body: ambiguousTargetError{}},
		},
	},
})
