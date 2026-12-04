//go:build testhooks

package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/_test/seed/timestamps",
	Auth:        authAny,
	Description: "Test hook: moves created_at (and, for an issue, updated_at, last_event_at and every event of it) on one event, issue, comment, message, ask or handoff row, which every product write stamps with now(). Exactly one member of {event, issue, comment, message, ask, handoff} must be set.",
	Handler:     (*server).seedTimestamps,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusOK, Response: testHookOK{}, Request: testSeedTimestampsInput{}},
})
