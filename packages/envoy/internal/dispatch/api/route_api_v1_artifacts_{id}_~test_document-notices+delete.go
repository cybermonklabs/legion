package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/artifacts/{id}/_test/document-notices",
	Auth:        authAny,
	Description: "Test hook: let the document's next notices through on this process again, and answer how many it dropped.",
	Handler:     (*server).passDocumentNotices,
	TestHook:    true,
	WriteClass:  scopeProject,
	ID:          &idRoute{Reason: "a test hook's document id, naming the notices this process hears rather than a stored document"},
	Shape:       routeShape{Status: http.StatusOK, Response: documentNoticesState{}},
})
