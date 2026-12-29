package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var routePostV1ArtifactsIdComments = declareRoute(routeDecl{
	OwnerRules: []store.OwnerRule{store.OwnerFiltersIssueKeys, store.OwnerJudgesSpecForm, store.OwnerWalksIssueTree, store.OwnerWritesTextReferences, store.OwnerMaintainsDocumentAnchors, store.OwnerMaintainsDocumentWork, store.OwnerStatesDerivedGraph},
	Method:     http.MethodPost,
	Pattern:    "/api/v1/artifacts/{id}/comments",
	Caller:     callerRule{Kind: callerSignedIn},
	Sight:      sightPath,
	Description: "Comment on a document or one of its quotes. An issue's document, its decisions document included, is 400 ARTIFACT_LINKED whether or not it is retired, naming its issue's routes: comment on it through POST /api/v1/issues/{key}/comments. A reply names the comment it answers in reply_to, and one block of it in reply_to_block. " + replyQuoteDescription("reply_to_block", "INVALID_COMMENT") + " A reply to a deleted comment is 409 POST_DELETED: a withdrawn post takes no new text. visibility is taken as POST /api/v1/issues/{key}/comments takes it, with the same refusals: project, the default, writes the comment as every comment is written; author is refused 400 VISIBILITY_NOT_ADMITTED, naming the kind comment, and 403 AUTHOR_NAMES_NOBODY on a credential that proves no author, the deployment's shared bearer; any other word is 400 INVALID_ATTRIBUTE_VALUE; and each refusal stores nothing. A comment on a quote of a retired document, which takes no new text, is 409 DOCUMENT_RETIRED and writes nothing. A reply to a thread on a quote of a retired document is taken, and writes nothing into the document. " + commentPartiesDescription +
		" " + limitedCommentMentionDescription +
		" This route creates comments and suggestions. The document must not belong to an issue or to an " +
		"agent conversation.",
	Handler:    (*server).createArtifactComment,
	Replay:     commentReplay,
	Successor:  successorIs(http.MethodPost, "/artifacts/{id}/comments"),
	WriteClass: scopeProject,
	Delegation: delegationDocumentComment,
	ID:         &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Shape: routeShape{
		Status: http.StatusCreated, Response: commentWriteResponse{}, Request: commentInput{}, Advice: writeAdvice{},
	},
})
