package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/artifacts/{id}/asks",
	Caller:  callerRule{Kind: callerSignedIn},
	Sight:   sightPath,
	Description: "List a document's asks." +
		" The state query accepts all, open or answered. Omit it to select all states. The document must not " +
		"belong to an issue or to an agent conversation.",
	Handler:      (*server).listArtifactAsks,
	Successor:    successorIs(http.MethodGet, "/artifacts/{id}/asks"),
	ID:           &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Read:         readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route lists the document's asks that existed then, each at its newest state event at or before the cut."},
	Shape:        routeShape{Status: http.StatusOK, Response: []shapedAsk{}, Params: artifactAsksQuery{}},
	AbsentFields: asof.AskFields("/*"),
})
