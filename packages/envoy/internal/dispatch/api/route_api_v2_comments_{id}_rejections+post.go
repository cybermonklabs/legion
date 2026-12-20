package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/comments/{id}/rejections", Auth: authAny, Versions: onlyV2,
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
		Handler:  s.postCommentRejectionV2,
		Resource: "rejections", Kind: kindCollection, Key: "{id}",
		Body: requestBody{Kind: bodyJSON, Type: commentRejectionInput{}},
		Shape: routeShape{
			Status: http.StatusOK, Response: heldRejection{},
			// A precondition the live document no longer meets (docs.ErrPreconditionFailed), and
			// kept text the reject wrote again that a concurrent change removed first
			// (docs.ErrEditLost).
			Refusals: []routeAnswer{
				{Status: http.StatusConflict, Body: editPreconditionError{}},
				{Status: http.StatusConflict, Body: editLostError{}},
			},
		},
		Scope: scopeProject, ProjectOf: projectPathComment,
		IDs:    v2CommentIDs(),
		Reread: (*server).rereadComment,
		// The reject takes its mark out, and an insert's text with it (docs.RejectSuggestion),
		// projects the margin record again and writes the document's next version.
		Refusals: documentContentRefusals(
			undeclaredKeyRefusal, commentMissingRefusal, issueClosedRefusal, postDeletedRefusal, documentDeletedRefusal,
			editLostRefusal, documentPreconditionRefusal, editPreconditionMalformedRefusal,
			apicode.Refusal{Condition: apicode.SuggestionActionInvalid, Code: apicode.InvalidSuggestion},
			apicode.Refusal{Condition: apicode.SuggestionDecided, Code: apicode.AlreadyActioned},
			apicode.Refusal{Condition: apicode.SuggestionMarkGone, Code: apicode.AnchorOrphaned},
		),
	}
})
