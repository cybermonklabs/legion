package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/comments/{id}/state", Auth: authAny, Versions: onlyV2,
		Description: "Move a comment's thread to a state, its body by state. {state: resolved} resolves it, for any " +
			"caller, a bearer naming its session in actor; it is also how a suggestion that can no longer be accepted or " +
			"rejected is closed. {state: open} reopens a resolved thread root (a resolved reply or ask thread's comment " +
			"is 400 INVALID_COMMENT). {state: accepted} accepts a suggestion: its replacement is applied to the live " +
			"document and a version is named after the comment, and the answer carries lost, whether the document " +
			"already lacks the accepted text (null when the check reached no verdict); an anchor the document no longer " +
			"holds is recorded orphaned and refused. {state: rejected} rejects a suggestion and removes its mark. " +
			"{state: rejected} takes an optional precondition, as an edit's ({blocks: [{id, token}]} naming the blocks the " +
			"suggestion spans, or {document}), which holds the reject to the tokens the caller read: one the live document " +
			"no longer meets is 409 PRECONDITION_FAILED and writes nothing, and a reject that sends one writes the " +
			"document's next version in its own request, so kept text it wrote again that a concurrent change removed " +
			"first is 409 EDIT_LOST_TO_CONCURRENT_CHANGE and writes nothing. Each " +
			"of open, accepted and rejected records its writer: a session names itself in actor where its credential " +
			"proves none; a person's own credential - a browser cookie, or a personal token holding the person scope - " +
			"is that person and names nothing. Accepting an unanchored suggestion, and accepting or rejecting a comment " +
			"with no suggestion, are 400 INVALID_SUGGESTION. A " +
			"suggestion already accepted or rejected is a thread resolved by whoever decided it: accepting, rejecting or " +
			"resolving it is 409 ALREADY_ACTIONED, but for the body equal to its state from the writer who decided it. A " +
			"body equal to the comment's present state, from the caller who set it, answers 200 and writes nothing (an " +
			"accept's answer with lost null), and {state: resolved} from the writer who accepted or rejected a suggestion " +
			"is such a body; an open thread records no setter, so a body of open on an open thread writes nothing whoever " +
			"sends it. Answers the comment; 400 STATE_INVALID for any other state, 409 ISSUE_CLOSED on a closed issue " +
			"for every body but one that writes nothing and a resolve of a decided suggestion, 404 COMMENT_NOT_FOUND.",
		Handler:  s.putCommentStateV2,
		Resource: "state", Kind: kindState,
		Body: requestBody{Kind: bodyStateUnion, Arms: map[string]any{
			"open":     commentStateInput{},
			"resolved": resolveCommentStateInput{},
			"accepted": commentStateInput{},
			"rejected": rejectCommentStateInput{},
		}},
		Shape: routeShape{
			Status: http.StatusOK, Response: shapedComment{},
			Also: []routeAnswer{{Status: http.StatusOK, Body: acceptedComment{}}},
			// A reject held to tokens the live document no longer meets (docs.ErrPreconditionFailed),
			// and an accept, or a reject held to tokens, whose text a concurrent change removed
			// first (docs.ErrEditLost).
			Refusals: []routeAnswer{
				{Status: http.StatusConflict, Body: editPreconditionError{}},
				{Status: http.StatusConflict, Body: editLostError{}},
			},
		},
		Scope: scopeProject, ProjectOf: projectPathComment,
		IDs:    v2CommentIDs(),
		Reread: (*server).rereadComment,
		// A state projects the margin record again, and an accept writes the suggestion's
		// replacement into the document (docs.AcceptSuggestion), a reject takes its mark out, held
		// to the precondition it sends (docs.RejectSuggestion).
		Refusals: documentContentRefusals(
			undeclaredKeyRefusal, commentMissingRefusal, commentInvalidRefusal, issueClosedRefusal, postDeletedRefusal, documentDeletedRefusal,
			editLostRefusal, documentPreconditionRefusal,
			apicode.Refusal{Condition: apicode.EditPreconditionMalformed, Code: apicode.InvalidPrecondition},
			apicode.Refusal{Condition: apicode.SuggestionActionInvalid, Code: apicode.InvalidSuggestion},
			apicode.Refusal{Condition: apicode.SuggestionDecided, Code: apicode.AlreadyActioned},
			apicode.Refusal{Condition: apicode.SuggestionMarkGone, Code: apicode.AnchorOrphaned},
			apicode.Refusal{Condition: apicode.AcceptRefused, Code: apicode.InvalidOp},
		),
	}
})
