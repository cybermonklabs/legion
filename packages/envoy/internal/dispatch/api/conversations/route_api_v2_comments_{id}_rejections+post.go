package conversations

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/comments/{id}/rejections", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Description: "Reject a suggestion held to what the caller read {actor?, precondition}: precondition, as an " +
			"edit's, names every block the suggestion spans at the token the caller read ({blocks: [{id, token}]}), " +
			"or the whole document's token ({document}) where the caller cannot name them. A missing or malformed " +
			"precondition, and a block guard that leaves out a block the suggestion spans, are 400 " +
			"INVALID_PRECONDITION and write nothing; a precondition the live document no longer meets is 409 " +
			"PRECONDITION_FAILED, with the tokens it carries now, and writes nothing. The reject writes the " +
			"document's next version in its own request, so kept text it wrote again that a concurrent change " +
			"removed first is 409 EDIT_LOST_TO_CONCURRENT_CHANGE and writes nothing. Otherwise it is the reject of " +
			"PUT /api/v2/comments/{id}/state {state: rejected}: it records its writer, a session naming itself in " +
			"actor where its credential proves none; a comment with no suggestion is 400 INVALID_SUGGESTION, a " +
			"decided suggestion 409 ALREADY_ACTIONED, and an anchor the document no longer holds is recorded " +
			"orphaned and 409 ANCHOR_ORPHANED. Answers the comment, with tokens: the document's token on the tree " +
			"the reject was judged on and on the tree it left ({document: {before, after}}), and each top-level block " +
			"whose token it changed ({blocks: [{id, before, after}]}), so a client holding a later write to tokens " +
			"it read before this one swaps each before for its after. 409 ISSUE_CLOSED on a closed issue, 404 " +
			"COMMENT_NOT_FOUND.",
		Handler:  (&Server{Server: s}).postCommentRejectionV2,
		Resource: "rejections", Kind: core.KindCollectionForAPI, Key: "{id}",
		Body: core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: commentRejectionInput{}},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: HeldRejection{},
			Refusals: []core.RouteAnswer{
				{Status: http.StatusConflict, Body: core.EditPreconditionError{}},
				{Status: http.StatusConflict, Body: core.EditLostError{}},
			},
		},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathCommentForAPI,
		IDs: V2CommentIDs(),
		Reread: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request, arg2 string, arg3 int, arg4 []byte) {
			(&Server{Server: apiMoveServer}).rereadComment(arg0, arg1, arg2, arg3, arg4)
		},
		Refusals: core.DocumentContentRefusals(core.PlanDocumentWriteRefusals(
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, CommentMissingRefusal, core.AnchorDocumentMissingRefusal, core.IssueClosedRefusal, core.PostDeletedRefusal, core.DocumentDeletedRefusal,
			core.EditLostRefusal, documentkit.DocumentPreconditionRefusal, documentkit.EditPreconditionMalformedRefusal,
			apicode.Refusal{Condition: apicode.SuggestionActionInvalid, Code: apicode.InvalidSuggestion},
			apicode.Refusal{Condition: apicode.SuggestionDecided, Code: apicode.AlreadyActioned},
			apicode.Refusal{Condition: apicode.SuggestionMarkGone, Code: apicode.AnchorOrphaned},
			core.RetiredDecisionsWrittenRefusal,
		)...),
	}
})
