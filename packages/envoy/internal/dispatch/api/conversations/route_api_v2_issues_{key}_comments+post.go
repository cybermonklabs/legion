package conversations

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/goingkit"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Going: goingapi.Declared{Undo: goingapi.Undo{Method: http.MethodDelete, Pattern: "/comments/{id}", Compare: []string{"body", "edited_at"},
			Held: map[string]goingapi.Undo{"suggestion": {Method: http.MethodPut, Pattern: "/comments/{id}/state", Body: map[string]any{"state": "rejected"},
				Compare: []string{"body", "edited_at", "suggestion"}}}},
			Records: map[string]string{"reply_to": "GET /issues/{key}/comments", "ask_id": "GET /issues/{key}/asks"}, Row: "Comment on", Words: goingkit.GoingCommentWords, Example: "add a comment that the fix is on staging"},

		Method: http.MethodPost, Pattern: "/issues/{key}/comments", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2, TargetsPathIssue: true,
		Sight: routing.SightPath,
		Description: "Comment on an issue, a quote of one of its documents, or an ask, a bearer naming its session in actor. " +
			core.CommentPartiesDescription + " Explicit mentions targets for agents are role:<name> or session:<id>. " +
			issuekit.LimitedCommentMentionDescription + replyRecipientDescription +
			"A reply names the comment it answers in reply_to and one block of it in reply_to_block; with ask_id in place of " +
			"reply_to, reply_to_block names one part of that ask. A suggestion replace_with proposes text for its anchored quote. " +
			"under names the node of the issue's conversation tree the comment is written under: the issue itself, dispatch://KEY, which writes it at the top of the tree by one part_of, the answer and the comment.created event repeating the address in under; a requirement or a check of the issue, a rejected one included, under which it stands the same way; or an ask or a comment of the issue, which makes it the reply to that ask or comment exactly as ask_id or reply_to would. after, sent with under, names the node right above the comment's place among the nodes that stand right under under, or under itself for the first place; the comment keeps that place whatever is written later, and without after it stands after every node under under made before it. An after that names no such node the caller can read is 400 UNDER_INPUT. responds_to names an earlier ask or comment of the issue that stands right under the same node as this comment: the comment then holds a responds_to to it, the conversation read sends that address, and without under the comment is written under the node that row stands under, and without after it stands after that row and the rows that respond to it. A responds_to that names no such row the caller can read is 400 UNDER_INPUT, and one on a comment of a document or beside anchor, reply_to, ask_id, reply_to_block or suggestion is 400 INVALID_COMMENT. A message takes its replies at POST /api/v2/issues/{key}/messages with in_reply_to, and under one is 400 UNDER_INPUT naming that route; an under that names no node of the issue the caller can read is 400 UNDER_INPUT in the same words whatever the cause, and one beside anchor, reply_to, ask_id, reply_to_block or suggestion is 400 INVALID_COMMENT. " +
			"A reply to a resolved thread reopens it, unless the root " +
			"is a decided suggestion. A closed issue takes a comment but refuses a suggestion, 409 ISSUE_CLOSED; a " +
			"reply to a deleted comment is 409 POST_DELETED, a withdrawn post taking no new text. Answers " +
			"201 the comment with ask_waiting_on and advice beside it; a repeat under its Idempotency-Key answers the " +
			"comment as it stands, its owed mentions sent again. 400 INVALID_COMMENT, MENTION_INPUT or TURN_REQUIRES_ASK " +
			"for a comment it refuses, 400 CAP_EXCEEDED past a bound, 409 ROUTE_CHANGED when the issue's route moves under " +
			"the write, 404 ISSUE_NOT_FOUND. " + core.BlockRangeAnchorDescription + core.CommentQuoteDescription(),
		Recovery: core.RecoverableWrite[core.CommentRecovery]{Write: (&Server{Server: s}).createIssueCommentV2, Replay: conversationkit.Of(s).ReplayComment}.On(s),
		Resource: "comments", Kind: routing.KindCollection, Key: "{id}",
		Body: routing.RequestBody{Kind: routing.BodyJSON, Type: core.CommentInput{}},
		Shape: core.RouteShape{
			Status: http.StatusCreated, Response: core.CommentWriteResponse{}, Advice: displaymodel.WriteAdvice{},
			Refusals: append(core.AnchorRefusalAnswers(), documentkit.UploadPreconditionRefusalAnswers()...),
		},
		Delegation: routing.DelegationIssueComment,
		Scope:      routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		Refusals: conversationkit.CommentWriteRefusals(
			documentkit.IssueMissingRefusal, core.IssueClosedRefusal, core.RetiredDecisionsWrittenRefusal,
			documentkit.DocumentPreconditionRefusal, core.AnchorDocumentMissingRefusal, commentDocumentMissingRefusal, core.AnchorBlockChangedRefusal,
			conversationkit.UnderRefusal, conversationkit.AfterRefusal, conversationkit.RespondsToRefusal,
		),
	}
})
