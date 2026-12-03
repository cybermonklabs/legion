package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/asks/{id}/followers/{session_id}",
	Caller:      callerRule{Kind: callerOwnSession, Refusal: apicode.FollowerForbidden},
	OwnerRules:  []store.OwnerRule{store.OwnerActorFacts, store.OwnerCitedTuples, store.OwnerNamedSessionNode, store.OwnerSessionProject},
	Description: "Follow an ask (a credential holding the person scope for any session; every other for its own session alone). " + sessionSightDescription("A follow for a session", "the ask's"),
	Handler:     (*server).followAsk,
	Successor:   successorIs(http.MethodPut, "/asks/{id}/followers/{session_id}"),
	WriteClass:  scopeProject,
	ID:          &idRoute{Kind: "ask", NotFound: apicode.NotFound},
	Shape:       routeShape{Status: http.StatusNoContent, Request: actorInput{}, OptionalRequest: true},
})
