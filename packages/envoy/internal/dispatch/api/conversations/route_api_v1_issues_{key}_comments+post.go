package conversations

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var RoutePostV1IssuesKeyComments = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/issues/{key}/comments", TargetsPathIssue: true,
	Caller: routing.Caller{Kind: routing.CallerSignedIn},
	Sight:  routing.SightPath,
	Description: "Comment on an issue, a document quote, or an ask. under names the node of the issue's conversation tree the comment is written under: the issue itself, dispatch://KEY, which writes it at the top of the tree by one part_of, the answer and the comment.created event repeating the address in under; a requirement or a check of the issue, a rejected one included, under which it stands the same way; or an ask or a comment of the issue, which makes it the reply to that ask or comment exactly as ask_id or reply_to would. after, sent with under, names the node right above the comment's place among the nodes that stand right under under, or under itself for the first place; the comment keeps that place whatever is written later, and without after it stands after every node under under made before it. An after that names no such node the caller can read is 400 UNDER_INPUT, but where the node after names stands under a criterion that stands right under under, with only criteria between them, as the read without include=criteria lists that node under under, the comment stands right after that criterion. responds_to names an earlier ask or comment of the issue that stands right under the same node as this comment: the comment then holds a responds_to to it, the conversation read sends that address, and without under the comment is written under the node that row stands under, and without after it stands after that row and the rows that respond to it. A responds_to that names no such row the caller can read is 400 UNDER_INPUT, and one on a comment of a document or beside anchor, reply_to, ask_id, reply_to_block or suggestion is 400 INVALID_COMMENT. A message takes its replies at POST /api/v2/issues/{key}/messages with in_reply_to, and under one is 400 UNDER_INPUT naming that route; an under that names no node of the issue the caller can read is 400 UNDER_INPUT in the same words whatever the cause, and one beside anchor, reply_to, ask_id, reply_to_block or suggestion is 400 INVALID_COMMENT. A reply names the comment it answers in reply_to, and one block of it in reply_to_block; with ask_id in place of reply_to, reply_to_block names one part of that ask. " + core.CommentQuoteDescription() + " A reply to a deleted comment is 409 POST_DELETED: a withdrawn post takes no new text. visibility is project, the default, which writes the comment as every comment is written, for every reader its issue or document has; author is refused 400 VISIBILITY_NOT_ADMITTED, naming the kind comment, because not every read of a comment binds the visibility predicate, and 403 AUTHOR_NAMES_NOBODY on a credential that proves no author, the deployment's shared bearer; any other word is 400 INVALID_ATTRIBUTE_VALUE; and each refusal stores nothing. A comment on a quote of a retired document, which takes no new text, is 409 DOCUMENT_RETIRED and writes nothing; in an issue's decisions document once it is retired it is 409 DECISIONS_ARE_NODES instead: a decision is a `decision` block in the spec. A reply to a thread on a quote of a retired document is taken, and writes nothing into the document. " + core.CommentPartiesDescription +
		" " + issuekit.LimitedCommentMentionDescription + replyRecipientDescription +
		" Create a comment, thread reply or suggestion. " + core.BlockRangeAnchorDescription +
		"A reply uses its root’s anchor and cannot supply a separate anchor. reply_to_block names " +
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
	Recovery: func(s *core.Server) core.RecoveryRoute {
		return core.RecoverableWrite[core.CommentRecovery]{Write: (&Server{Server: s}).createComment, Replay: conversationkit.Of(s).ReplayComment}.On(s)
	},
	Successor:  core.SuccessorIs(http.MethodPost, "/issues/{key}/comments"),
	WriteClass: routing.ScopeProject,
	Delegation: routing.DelegationIssueComment,
	Shape: core.RouteShape{
		Status: http.StatusCreated, Response: core.CommentWriteResponse{}, Request: core.CommentInput{}, Advice: displaymodel.WriteAdvice{},
	},
})
