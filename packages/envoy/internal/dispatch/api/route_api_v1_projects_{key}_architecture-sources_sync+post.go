package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var routePostV1ProjectsKeyArchitectureSourcesSync = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/projects/{key}/architecture-sources/sync",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightPath,
	Description: "Import every architecture source of a project now, each whatever another's import did; 200 carries every updated row in the order the sources were added, each with its own last_error (an access failure included).",
	Handler:     (*server).syncArchitectureSources,
	// A second run finds what the first imported unchanged, and imports the rest.
	Resumes:    true,
	Successor:  successorIs(http.MethodPost, "/projects/{key}/architecture-syncs"),
	WriteClass: scopeProject,
	Shape:      routeShape{Status: http.StatusOK, Response: []model.ArchitectureSource{}},
})
