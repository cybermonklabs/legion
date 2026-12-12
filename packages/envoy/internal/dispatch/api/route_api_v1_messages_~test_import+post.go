package api

import "net/http"

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/messages/_test/import",
	Auth:        authAny,
	Description: "Test hook: store one issue message under its preassigned target UUID, with its source author and creation time at its first node and row insertion, as a historical record and never a send: no event, delivery attempt, recovery point or listener call, even for a targeted root or a body that mentions a session. Verifies the source body's bytes before deriving its references from the whole preassigned map. A reply names its source parent through that map; a root may name its source target, which its row keeps with no delivery attempt.",
	Handler:     (*server).importMessageFixture,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusCreated, Response: fixtureMessageReceipt{}, Request: fixtureMessageInput{}},
})
