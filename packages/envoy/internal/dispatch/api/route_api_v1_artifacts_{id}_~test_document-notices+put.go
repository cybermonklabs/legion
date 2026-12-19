package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/artifacts/{id}/_test/document-notices",
	Auth:        authAny,
	Description: "Test hook: drop every notice of the document this process hears from now on (its head, its change, its removal and its editors), as a notice lost between processes is.",
	Handler:     (*server).dropDocumentNotices,
	TestHook:    true,
	WriteClass:  scopeProject,
	ID:          &idRoute{Reason: "a test hook's document id, naming the notices this process hears rather than a stored document"},
	Shape:       routeShape{Status: http.StatusNoContent},
})
