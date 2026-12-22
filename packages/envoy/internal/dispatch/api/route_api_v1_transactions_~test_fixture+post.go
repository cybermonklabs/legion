package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/transactions/_test/fixture",
	Auth:        authAny,
	Sight:       sightDeployment,
	Description: "Test hook: {way, hold_ms, fail, keep_ms} opens one controlled transaction on this process's named way or connection source, holds and ends it, and answers the identities it read from inside it.",
	Handler:     (*server).runTransactionFixture,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusOK, Response: transactionFixtureAnswer{}, Request: transactionFixtureInput{}},
})
