package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/_test/schema-recheck/hold",
	Auth:    authAny,
	Description: "Test hook: hold this process's schema-admission re-check, answering its counts as the hold leaves them. " +
		"From its next tick until POST /api/v1/_test/schema-recheck/release, the held re-check runs no pass: it reads " +
		"nothing and closes no document socket, and counts each tick it lets go by as skipped " +
		"(GET /api/v1/artifacts/_test/schema-rechecks). The hook holds the re-check of the process the call reached alone. " +
		"404 TEST_HOOKS_OFF where the document service carries no test hooks.",
	Handler:    (*server).holdSchemaRecheck,
	TestHook:   true,
	WriteClass: scopeDeployment,
	Shape:      routeShape{Status: http.StatusOK, Response: docs.SchemaRecheckCounts{}},
})
