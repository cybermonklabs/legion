package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/artifacts/{id}/edits",
	Auth:    authAny,
	Description: "Apply quote-anchored edit ops with an optional optimistic-concurrency precondition. On an issue Legion runs, an edit of its spec or Verification document by a session that is no person and no architect of the issue or of an issue above it is 403 DOCUMENT_WRITER_NOT_ARCHITECT." +
		" The id must be a UUID. An edit returns 400 INVALID_ASK_BLOCK if it adds or changes an ask that " +
		"lacks the required paragraphs or that settlement cannot read. An ask must have one or more " +
		"paragraphs followed by at most one bullet list. An unchanged ask does not cause this refusal. An " +
		"added or changed check block that breaks a ci_check or ci_repo rule returns 400 INVALID_CI_CHECK. If a " +
		"concurrent browser deletion removes the edit before Dispatch renders the version, the whole batch " +
		"returns 409 EDIT_LOST_TO_CONCURRENT_CHANGE and writes nothing. If Dispatch detects the loss after " +
		"commit when it publishes the edit, the batch returns 200 with the lost operation indexes in " +
		routeDescriptionNumbers.Sprintf("lost_ops. Dispatch refuses a batch if its combined insert and replacement Markdown exceeds %d weighted elements. ",
			pmdoc.MaxDocumentElements) +
		fmt.Sprintf("It refuses an edit if the Markdown that GET .../text returns would exceed %d MiB ", pmdoc.MaxDocumentBytes>>20) +
		"and be longer than before. It also refuses an increase in rendered Markdown weight if the result " +
		routeDescriptionNumbers.Sprintf("exceeds %d weighted elements. A live state that ygo cannot decode as one update is refused. Each ",
			pmdoc.MaxDocumentElements) +
		"refusal returns 413 CAP_EXCEEDED, puts the reason in error and writes nothing.",
	Handler:    (*server).editArtifact,
	Successor:  successorIs(http.MethodPost, "/artifacts/{id}/edits"),
	WriteClass: scopeProject,
	ID:         &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Shape: routeShape{
		Status: http.StatusOK, Response: editArtifactResponse{}, Request: editArtifactInput{}, Advice: writeAdvice{},
		Refusals: []routeAnswer{
			{Status: http.StatusConflict, Body: editPreconditionError{}},
			{Status: http.StatusConflict, Body: editLostError{}},
			{Status: http.StatusConflict, Body: ambiguousTargetError{}},
		},
	},
})
