package api

import "net/http"

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/comments/_test/import",
	Auth:        authAny,
	Description: "Test hook: create one issue- or document-owned comment under its preassigned target UUID, with source author and creation time at its initial node and row insertion. Verifies source body bytes before deriving references from the whole map; keeps ordinary creation, event and mention semantics. Resolution remains a separate ordinary operation.",
	Handler:     (*server).importCommentFixture,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusCreated, Response: fixtureCommentReceipt{}, Request: fixtureCommentInput{}},
})
