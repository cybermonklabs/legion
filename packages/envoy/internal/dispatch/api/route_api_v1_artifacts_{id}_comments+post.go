package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/artifacts/{id}/comments",
	Caller:      callerRule{Kind: callerSignedIn},
	OwnerRules:  []store.OwnerRule{store.OwnerActorFacts, store.OwnerBareKeyExistence, store.OwnerCitedTuples, store.OwnerDeliverySession, store.OwnerIssueAncestors, store.OwnerLookupDocumentAnchoredAsks, store.OwnerLookupDocumentAnchoredComments, store.OwnerLookupOpenApprovalAsks, store.OwnerNamedSessionNode, store.OwnerReferenceRows, store.OwnerSessionProject},
	Description: "Comment on a document or one of its quotes. A reply names the comment it answers in reply_to, and one block of it in reply_to_block. " + replyQuoteDescription("reply_to_block", "INVALID_COMMENT") + " A reply to a deleted comment is 409 POST_DELETED: a withdrawn post takes no new text. " + commentPartiesDescription + " " + sessionSightDescription("A mention of a session, or of a role whose holder is a session,", "the document's"),
	Handler:     (*server).createArtifactComment,
	Successor:   successorIs(http.MethodPost, "/artifacts/{id}/comments"),
	WriteClass:  scopeProject,
	ID:          &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Shape: routeShape{
		Status: http.StatusCreated, Response: commentWriteResponse{}, Request: commentInput{}, Advice: writeAdvice{},
	},
})
