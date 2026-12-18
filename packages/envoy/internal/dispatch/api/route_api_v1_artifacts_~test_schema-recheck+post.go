package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/artifacts/_test/schema-recheck",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightDeployment,
	Description: "Test hook: run one pass of this process's schema-admission re-check now, as its ticker does every live window of the registry, and answer {closed}: how many writable document sockets the pass closed.",
	Handler:     (*server).recheckSchemaAdmission,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusOK, Response: schemaRecheckAnswer{}},
})
