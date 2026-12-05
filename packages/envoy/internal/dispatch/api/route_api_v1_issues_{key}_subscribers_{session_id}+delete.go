package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/issues/{key}/subscribers/{session_id}",
	Caller:      callerRule{Kind: callerPerson},
	OwnerRules:  []store.OwnerRule{store.OwnerSessionProject},
	Description: "Unsubscribe a session from an issue.",
	Handler:     (*server).unsubscribeIssueSession,
	Successor:   successorIs(http.MethodDelete, "/issues/{key}/subscribers/{session_id}"),
	WriteClass:  scopeProject,
	Shape:       routeShape{Status: http.StatusNoContent},
})
