package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/issues/resolve",
	Auth:        authAny,
	Sight:       sightUntilPrivate,
	Description: "Resolve ?ref=<KEY | owner/repo#n> to an issue key.",
	Handler:     (*server).resolveIssue,
	Successor:   deletedFor(http.MethodGet, "/issues?ref={ref}"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route resolves owner/repo#n by the external links that the issues held at the cut."},
	Shape:       routeShape{Status: http.StatusOK, Response: issueRefResolved{}, Params: issueResolveQuery{}},
	// The route answers keys: a key gives no ask's wording.
	AbsentFields: []asof.AbsentField{},
})
