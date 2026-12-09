package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/artifacts/{id}/_test/stored-version",
	Auth:        authAny,
	Description: "Test hook: {markdown, yjs_update_v1_b64, task_progress} appends, with no event, a version whose stored markdown is markdown byte for byte and records the issue's task count from it, or with task_progress uncounted clears that count and leaves its stamp; given a browser's whole Yjs state, it first seeds that tree into the document's empty live tree. Answers {version}.",
	Handler:     (*server).seedStoredVersion,
	TestHook:    true,
	WriteClass:  scopeProject,
	ID:          &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Shape:       routeShape{Status: http.StatusOK, Response: storedVersionAnswer{}, Request: storedVersionInput{}},
})
