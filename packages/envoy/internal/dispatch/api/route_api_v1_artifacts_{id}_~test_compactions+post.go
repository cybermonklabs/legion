package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/artifacts/{id}/_test/compactions",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightPath,
	Description: "Test hook: compact the document's stored rows now. A positive hold_ms releases its armed pause after that many milliseconds, at most 60000.",
	Handler:     (*server).forceCompaction,
	TestHook:    true,
	WriteClass:  scopeProject,
	ID:          &idRoute{Reason: "a test hook's document id, naming the document a compaction will reach"},
	Shape:       routeShape{Status: http.StatusOK, Request: forceCompactionInput{}, Response: docs.ForcedCompaction{}},
})
