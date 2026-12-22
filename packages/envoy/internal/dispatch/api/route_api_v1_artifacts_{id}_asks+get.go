package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/artifacts/{id}/asks", ProjectOf: projectPathArtifact, DocumentPath: DocumentByID,
	Auth: authAny,
	Description: "List a document's asks." +
		" The state query accepts all, open or answered. Omit it to select all states. The document must not " +
		"belong to an issue or to an agent conversation.",
	Handler:   (*server).listArtifactAsks,
	Successor: successorIs(http.MethodGet, "/artifacts/{id}/asks"),
	ID:        &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route lists the document's asks that existed then, each at its newest state event at or before the cut."},
	Shape:     routeShape{Status: http.StatusOK, Response: []shapedAsk{}, Params: artifactAsksQuery{}},
	// The list takes no ?thread=1: unlike the issue's list, it gives no ask's thread.
	AbsentFields: asof.AskFields("/*"),
})
