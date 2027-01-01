package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/me/agent-tokens", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight:      routing.SightOwn,
		OwnerRules: []ownerrule.Rule{store.OwnerManagesPersonalTokens},
		Read:       s.DeclaredRead("GET /api/v1/me/agent-tokens"),
		Description: "The caller's personal agent tokens, newest first, each with its expires_at: " +
			"a revoked token stays listed with its revoked_at; a read-only token lists read. " +
			"A request made with a token leaves out each other token that lists a project the request may not see. " +
			"Needs the person scope. " +
			"limit 1 to 200 (default 50) and offset; {items, total, limit, offset}.",
		Handler:  (&Server{Server: s}).listAgentTokensV2,
		Resource: "agent-tokens", Kind: routing.KindCollection, Key: "{id}",
		Going:       goingapi.Declared{LeftOut: "it lists the person's own agent tokens, and the bar reads no credential"},
		Query:       agentTokensV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[model.AgentToken]{}},
		Refusals:    core.ListRefusals(),
		RefusalForm: routing.RefusalProblem,
	}
})
