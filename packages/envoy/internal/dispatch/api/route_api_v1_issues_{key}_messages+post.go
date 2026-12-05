package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/issues/{key}/messages",
	Caller:      callerRule{Kind: callerSignedIn},
	OwnerRules:  []store.OwnerRule{store.OwnerActorFacts, store.OwnerBareKeyExistence, store.OwnerCitedTuples, store.OwnerDeliverySession, store.OwnerNamedSessionNode, store.OwnerReferenceRows, store.OwnerSessionProject, store.OwnerSessionSight},
	Description: "Post an issue message; target and delivery address a session or role. A reply names the message it answers in in_reply_to, and one block of it in in_reply_to_block. " + replyQuoteDescription("in_reply_to_block", "INVALID_MESSAGE") + " A reply to a deleted message is 409 POST_DELETED: a withdrawn post takes no new text. " + sessionSightDescription("A target that is a session, a role whose holder is a session, or the session a person's reply inherits from its thread,", "the issue's"),
	Handler:     (*server).createMessage,
	Successor:   successorIs(http.MethodPost, "/issues/{key}/messages"),
	WriteClass:  scopeProject,
	Shape: routeShape{
		Status: http.StatusCreated, Response: shapedMessage{}, Request: createMessageInput{}, Advice: writeAdvice{},
	},
})
