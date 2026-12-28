package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
)

var _ = declareRoute(routeDecl{
	Method:       http.MethodGet,
	Pattern:      "/api/v1/issues/{key}/artifacts",
	Caller:       callerRule{Kind: callerSignedIn},
	Sight:        sightPath,
	Description:  "List an issue's documents and files. A deleted document is left out; include_deleted=true lists it too, with its deleted_at and deleted_by, and a value other than true or false is 400 INVALID_QUERY. versions=latest returns only the latest and most recently reviewed versions, with version_count for the full history.",
	Handler:      (*server).listArtifacts,
	Successor:    successorIs(http.MethodGet, "/issues/{key}/artifacts"),
	Read:         readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route lists the documents and files that the issue held then, each with its name, its versions and its approval at the cut. " + asOfRemovedDocumentNotListed},
	Shape:        routeShape{Status: http.StatusOK, Response: []artifactRead{}, Params: issueArtifactsQuery{}},
	AbsentFields: asof.DocumentFields("/*"),
})
