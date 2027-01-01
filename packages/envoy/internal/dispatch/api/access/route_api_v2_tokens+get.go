package access

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/tokens", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight:      core.SightOwnForAPI,
		OwnerRules: []store.OwnerRule{store.OwnerManagesPersonalTokens},
		Read:       s.DeclaredRead("GET /api/v1/me/agent-tokens"),
		Description: "The caller's personal agent tokens, newest first, each with its expires_at: " +
			"a revoked token stays listed with its revoked_at; a read-only token lists read. " +
			"A request made with a token leaves out each other token that lists a project the request may not see. " +
			"Needs the person scope. " +
			core.TokenListText,
		Handler:  (&Server{Server: s}).listTokens,
		Resource: "tokens", Kind: core.KindCollectionForAPI, Key: "{id}",
		Query:       tokenListQuery{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: dispatchwire.List[Token]{}},
		List:        core.TokenListBounds,
		Refusals:    core.TokenListRefusals(),
		RefusalForm: core.RefusalProblem,
	}
})
