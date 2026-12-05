package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/issues/{key}/comments",
	Caller:      callerRule{Kind: callerSignedIn},
	OwnerRules:  []store.OwnerRule{store.OwnerActorFacts, store.OwnerBareKeyExistence, store.OwnerCitedTuples, store.OwnerDeliverySession, store.OwnerIssueAncestors, store.OwnerLookupDocumentAnchoredAsks, store.OwnerLookupDocumentAnchoredComments, store.OwnerNamedSessionNode, store.OwnerReferenceRows, store.OwnerSessionProject},
	Description: "Comment on an issue, a document quote, or an ask. A reply names the comment it answers in reply_to, and one block of it in reply_to_block; with ask_id in place of reply_to, reply_to_block names one part of that ask. " + replyQuoteDescription("reply_to_block", "INVALID_COMMENT") + " A reply to a deleted comment is 409 POST_DELETED: a withdrawn post takes no new text. " + commentPartiesDescription + " " + sessionSightDescription("A mention of a session, or of a role whose holder is a session,", "the issue's"),
	Handler:     (*server).createComment,
	Successor:   successorIs(http.MethodPost, "/issues/{key}/comments"),
	WriteClass:  scopeProject,
	Shape: routeShape{
		Status: http.StatusCreated, Response: commentWriteResponse{}, Request: commentInput{}, Advice: writeAdvice{},
	},
})
