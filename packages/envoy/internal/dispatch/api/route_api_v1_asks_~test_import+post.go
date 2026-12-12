package api

import "net/http"

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/asks/_test/import",
	Auth:        authAny,
	Description: "Test hook: import one standalone question or approval request under its preassigned target UUID, with source author, creation time, metadata, lifecycle state, answer history and approval review standing, through the shared node-before-row, ask-state and review writers without publishing deliveries or adding document versions.",
	Handler:     (*server).importAskFixture,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusCreated, Response: fixtureAskReceipt{}, Request: fixtureAskInput{}},
})
