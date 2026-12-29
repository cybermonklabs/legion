package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/me/agent-tokens", Caller: callerRule{Kind: callerPerson}, Versions: onlyV2,
		Sight:      sightOwn,
		OwnerRules: []store.OwnerRule{store.OwnerManagesPersonalTokens},
		Read:       s.declaredRead("GET /api/v1/me/agent-tokens"),
		Description: "The caller's personal agent tokens, newest first, each with its expires_at: " +
			"a revoked token stays listed with its revoked_at; a read-only token lists read. " +
			"A request made with a token leaves out each other token that lists a project the request may not see. " +
			"Needs the person scope. " +
			"limit 1 to 200 (default 50) and offset; {items, total, limit, offset}.",
		Handler:  s.listAgentTokensV2,
		Resource: "agent-tokens", Kind: kindCollection, Key: "{id}",
		Query:    agentTokensV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: page[model.AgentToken]{}},
		Refusals: listRefusals(),
	}
})
