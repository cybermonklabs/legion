package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/_test/schema-recheck/release",
	Auth:    authAny,
	Description: "Test hook: release this process's schema-admission re-check, which POST /api/v1/_test/schema-recheck/hold " +
		"held, answering its counts as the release leaves them: its passes run again from its next tick. " +
		"404 TEST_HOOKS_OFF where the document service carries no test hooks.",
	Handler:    (*server).releaseSchemaRecheck,
	TestHook:   true,
	WriteClass: scopeDeployment,
	Shape:      routeShape{Status: http.StatusOK, Response: docs.SchemaRecheckCounts{}},
})
