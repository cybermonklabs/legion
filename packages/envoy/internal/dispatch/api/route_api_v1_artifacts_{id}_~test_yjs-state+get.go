package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/artifacts/{id}/_test/yjs-state", ProjectOf: projectPathArtifact, DocumentPath: DocumentRoom,
	Auth:        authAny,
	Sight:       sightPath,
	Description: "Test hook: read this process's live room of a document as an encoded Yjs state, and the state a fresh load of its stored history decodes to.",
	Handler:     (*server).getYjsState,
	TestHook:    true,
	ID:          &idRoute{Reason: "a test hook's document id, naming a live room rather than a stored document"},
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: docs.YjsState{}},
})
