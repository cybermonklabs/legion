package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/artifacts/{id}/asks",
	Caller:  callerRule{Kind: callerSignedIn},
	Sight:   sightPath,
	Description: "List a document's asks." +
		" The state query accepts all, open or answered. Omit it to select all states. The document must not " +
		"belong to an issue or to an agent conversation.",
	Handler:      (*server).listDocumentAsks,
	Successor:    successorIs(http.MethodGet, "/artifacts/{id}/asks"),
	ID:           &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Read:         readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route lists the document's asks that existed then, each at its newest state event at or before the cut."},
	Shape:        routeShape{Status: http.StatusOK, Response: []displaymodel.ShapedAsk{}, Params: artifactAsksQuery{}},
	AbsentFields: asof.AskFields("/*"),
})
