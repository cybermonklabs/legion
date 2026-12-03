package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/asks/{id}/answer",
	Caller:      callerRule{Kind: callerPerson},
	OwnerRules:  []store.OwnerRule{store.OwnerActorFacts, store.OwnerBareKeyExistence, store.OwnerCitedTuples, store.OwnerIssueAncestors, store.OwnerLookupDocumentAnchoredAsks, store.OwnerLookupDocumentAnchoredComments, store.OwnerLookupOpenApprovalAsks, store.OwnerReferenceRows, store.OwnerSessionProject},
	Description: "Answer an ask with selected options and/or text. The answer's ask.answered event reaches whoever asked, each follower of the ask, and each agent and role the text names, recorded on the event as named_targets: a reference inside code names nobody, a named person is not told, nothing the text names refuses the answer, and an approve-only token's answer names nobody. An Approve of an approval request is 409 SPEC_FORM when a text of a covered document breaks the form of The Spec.",
	Handler:     (*server).answerAsk,
	Successor:   successorIs(http.MethodPut, "/asks/{id}/state"),
	WriteClass:  scopeProject,
	ID:          &idRoute{Kind: "ask", NotFound: apicode.NotFound},
	// An approve-only token reaches this route for an approval request alone: answerAsk refuses it
	// the answer of every other ask, 403 APPROVE_ONLY_TOKEN, once the ask's kind is read
	// (ask_transitions.go).
	ApproveOnly:         true,
	ApproveState:        "answered",
	ApproveApprovalAsks: true,
	Shape: routeShape{
		Status: http.StatusOK, Response: shapedAsk{}, Request: answerAskInput{},
		Refusals: []routeAnswer{{Status: http.StatusConflict, Body: specFormError{}}},
	},
})
