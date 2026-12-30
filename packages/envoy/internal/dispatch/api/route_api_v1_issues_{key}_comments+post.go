package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var routePostV1IssuesKeyComments = core.DeclareRoute(core.RouteDecl{
	OwnerRules: []store.OwnerRule{store.OwnerFiltersIssueKeys, store.OwnerJudgesSpecForm, store.OwnerWalksIssueTree, store.OwnerWritesTextReferences, store.OwnerJudgesChecks, store.OwnerMaintainsDocumentAnchors, store.OwnerMaintainsDocumentWork, store.OwnerStatesDerivedGraph},
	Method:     http.MethodPost,
	Pattern:    "/api/v1/issues/{key}/comments", TargetsPathIssue: true,
	Caller: core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:  core.SightPathForAPI,
	Description: "Comment on an issue, a document quote, or an ask. A reply names the comment it answers in reply_to, and one block of it in reply_to_block; with ask_id in place of reply_to, reply_to_block names one part of that ask. " + core.ReplyQuoteDescription("reply_to_block", "INVALID_COMMENT") + " A reply to a deleted comment is 409 POST_DELETED: a withdrawn post takes no new text. visibility is project, the default, which writes the comment as every comment is written, for every reader its issue or document has; author is refused 400 VISIBILITY_NOT_ADMITTED, naming the kind comment, because not every read of a comment binds the visibility predicate, and 403 AUTHOR_NAMES_NOBODY on a credential that proves no author, the deployment's shared bearer; any other word is 400 INVALID_ATTRIBUTE_VALUE; and each refusal stores nothing. A comment on a quote of a retired document, which takes no new text, is 409 DOCUMENT_RETIRED and writes nothing; in an issue's decisions document once it is retired it is 409 DECISIONS_ARE_NODES instead: a decision is a `decision` block in the spec. A reply to a thread on a quote of a retired document is taken, and writes nothing into the document. " + core.CommentPartiesDescription +
		" " + core.LimitedCommentMentionDescription +
		" Create a comment, thread reply or suggestion. A comment anchor uses the same quote or mark_id forms " +
		"as an ask. A reply uses its root’s anchor and cannot supply a separate anchor. reply_to_block names " +
		"a block of the comment in reply_to, even if that comment is in an ask thread. If reply_to_block is " +
		"set, provide reply_to or ask_id. A missing target field or a block or part the target no longer has " +
		"returns 400 INVALID_COMMENT. On POST /api/v1/comments/{id}/reply, reply_to_block names a block of " +
		"comment {id}, not a part of an ask. The same quote fields apply on POST /api/v1/comments/{id}/reply " +
		"and POST /api/v1/artifacts/{id}/comments. A block quote ambiguity does not include candidate ranges. " +
		"The handler checks the target under the owner " +
		"lock before looking for the named block. A reply that predates the deletion keeps its body and " +
		fmt.Sprintf("place. A document margin holds at most %s per record and %s overall. A record contains ",
			docs.MaxMarginRecordSizeText(), docs.MaxMarginSizeText()) +
		"the comment and its replies or the " +
		"suggestion and its replacement. A write that exceeds either limit and increases its size returns 413 " +
		"CAP_EXCEEDED with the bound and both sizes. A quote mark returns 413 CAP_EXCEEDED if it increases " +
		fmt.Sprintf("mark IDs and authors past the document’s %s mark limit.", docs.MaxAnchorSizeText()),
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).createComment(arg0, arg1)
	},
	Replay:     core.CommentReplay,
	Successor:  core.SuccessorIs(http.MethodPost, "/issues/{key}/comments"),
	WriteClass: core.ScopeProjectForAPI,
	Delegation: core.DelegationIssueCommentForAPI,
	Shape: core.RouteShape{
		Status: http.StatusCreated, Response: core.CommentWriteResponse{}, Request: core.CommentInput{}, Advice: displaymodel.WriteAdvice{},
	},
})
