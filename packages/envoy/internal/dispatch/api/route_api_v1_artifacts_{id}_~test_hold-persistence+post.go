package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/artifacts/{id}/_test/hold-persistence", ProjectOf: projectPathArtifact, DocumentPath: DocumentRoom,
	Auth:        authAny,
	Sight:       sightPath,
	Description: "Test hook: hold this process's appends of a document's browser updates for a duration, or until another process's flush query for the document arrives.",
	Handler:     (*server).holdRoomPersistence,
	TestHook:    true,
	WriteClass:  scopeProject,
	ID:          &idRoute{Reason: "a test hook's document id, naming a live room rather than a stored document"},
	Shape:       routeShape{Status: http.StatusNoContent, Request: holdPersistenceInput{}},
})
