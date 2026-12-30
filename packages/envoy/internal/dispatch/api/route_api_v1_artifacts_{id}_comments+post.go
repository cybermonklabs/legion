package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var routePostV1ArtifactsIdComments = core.DeclareRoute(core.RouteDecl{
	OwnerRules: []store.OwnerRule{store.OwnerFiltersIssueKeys, store.OwnerJudgesSpecForm, store.OwnerWalksIssueTree, store.OwnerWritesTextReferences, store.OwnerJudgesChecks, store.OwnerMaintainsDocumentAnchors, store.OwnerMaintainsDocumentWork, store.OwnerStatesDerivedGraph},
	Method:     http.MethodPost,
	Pattern:    "/api/v1/artifacts/{id}/comments",
	Caller:     core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:      core.SightPathForAPI,
	Description: "Comment on a document or one of its quotes. An issue's document, its decisions document included, is 400 ARTIFACT_LINKED whether or not it is retired, naming its issue's routes: comment on it through POST /api/v1/issues/{key}/comments. A reply names the comment it answers in reply_to, and one block of it in reply_to_block. " + core.ReplyQuoteDescription("reply_to_block", "INVALID_COMMENT") + " A reply to a deleted comment is 409 POST_DELETED: a withdrawn post takes no new text. visibility is taken as POST /api/v1/issues/{key}/comments takes it, with the same refusals: project, the default, writes the comment as every comment is written; author is refused 400 VISIBILITY_NOT_ADMITTED, naming the kind comment, and 403 AUTHOR_NAMES_NOBODY on a credential that proves no author, the deployment's shared bearer; any other word is 400 INVALID_ATTRIBUTE_VALUE; and each refusal stores nothing. A comment on a quote of a retired document, which takes no new text, is 409 DOCUMENT_RETIRED and writes nothing. A reply to a thread on a quote of a retired document is taken, and writes nothing into the document. " + core.CommentPartiesDescription +
		" " + core.LimitedCommentMentionDescription +
		" This route creates comments and suggestions. The document must not belong to an issue or to an " +
		"agent conversation.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).createArtifactComment(arg0, arg1)
	},
	Replay:     core.CommentReplay,
	Successor:  core.SuccessorIs(http.MethodPost, "/artifacts/{id}/comments"),
	WriteClass: core.ScopeProjectForAPI,
	Delegation: core.DelegationDocumentCommentForAPI,
	ID:         &core.IdRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Shape: core.RouteShape{
		Status: http.StatusCreated, Response: core.CommentWriteResponse{}, Request: core.CommentInput{}, Advice: displaymodel.WriteAdvice{},
	},
})
