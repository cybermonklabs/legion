package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/live/_test/access",
	Auth:        authAny,
	Description: "Test hook: run one write of who may see what on this process, as the caller, in one transaction with its event: {op, project, visibility, kind, principal, session, group, members}, op one of visibility, add, remove, session_project, session_projects_filled, group_put and group_delete; it writes only where the store differs from what the op asks, answering written false and appending nothing where it does not; not fanned out.",
	Handler:     (*server).postAccessHook,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusOK, Response: accessHookAnswer{}, Request: accessHookInput{}},
})
