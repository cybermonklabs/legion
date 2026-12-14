package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/artifacts/{id}/_test/capture-visit",
	Auth:        authAny,
	Description: "Test hook: run one on-demand capture visit of a document in this process and answer what it recorded and left owed.",
	Handler:     (*server).runCaptureVisit,
	TestHook:    true,
	WriteClass:  scopeProject,
	// The visit reads the document's rows as stored, a document a delete marked included, which
	// the API's own reads refuse, so the hook resolves no prefix and answers no 404: an id written
	// at it reaches the visit as the caller wrote it.
	ID:    &idRoute{Reason: "a test hook's document id, which the capture visit reads as stored, a document a delete marked included"},
	Shape: routeShape{Status: http.StatusOK, Response: docs.CaptureVisit{}},
})
