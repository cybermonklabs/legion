package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/artifacts/{id}/_test/document-notices",
	Auth:        authAny,
	Description: "Test hook: count the notices of the document this process has dropped.",
	Handler:     (*server).getDroppedDocumentNotices,
	TestHook:    true,
	ID:          &idRoute{Reason: "a test hook's document id, naming the notices this process hears rather than a stored document"},
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: documentNoticesState{}},
})
