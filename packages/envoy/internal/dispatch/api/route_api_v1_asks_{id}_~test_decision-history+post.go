package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/asks/{id}/_test/decision-history",
	Auth:        authBearer,
	Description: "Test hook: copy a recorded answer or decline onto a scratch ask, keeping the original decision actor and time. The fixture says nothing about who may decide a live ask.",
	Handler:     (*server).copyHistoricalAskDecision,
	TestHook:    true,
	WriteClass:  scopeProject,
	ID:          &idRoute{Kind: "ask", NotFound: apicode.NotFound},
	Shape:       routeShape{Status: http.StatusNoContent, Request: historicalAskDecision{}},
})
