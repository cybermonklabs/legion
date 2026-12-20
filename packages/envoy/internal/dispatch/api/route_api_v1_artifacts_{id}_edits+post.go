package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/artifacts/{id}/edits",
	Auth:    authAny,
	Description: "Apply quote-anchored edit ops with an optional optimistic-concurrency precondition. A batch that is not a person's own (one whose credential does not hold the person scope: an agent's session, a pod's service account, the deployment's shared token) whose result drops the block of an answered ask, or retypes it, is 409 ANSWERED_ASK_KEPT, quoting each such ask's question and naming its node and its block's address, and writes nothing; a person's own, at a browser or through a token of theirs that holds the person scope, is taken. An edit of a retired document, which takes no new text, is 409 DOCUMENT_RETIRED and writes nothing; one of an issue's decisions document once it is retired is 409 DECISIONS_ARE_NODES instead: a decision is a `decision` block in the spec." +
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
		routeDescriptionNumbers.Sprintf("exceeds %d weighted elements. ", pmdoc.MaxDocumentElements) +
		editDecodeCapDescription + ". Each refusal returns 413 CAP_EXCEEDED, puts the reason in error and writes nothing.",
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

// editDecodeCapDescription is what both versions of the edits route say of an edit past the decode
// cap, up to the code each version refuses it with.
var editDecodeCapDescription = routeDescriptionNumbers.Sprintf("A live document keeps the items its earlier versions "+
	"deleted, so an edit can leave a live state past the %d items ygo decodes in one update even with small text. When "+
	"no process may hold the document's room, Dispatch then replaces the stored history with a single update, keeps "+
	"saved versions, block IDs, anchors and margin records, and applies the edit. When a process may hold the room, or "+
	"another rebuild of the document runs, the edit is refused with the cause and the next step", docs.MaxUpdateItems())
