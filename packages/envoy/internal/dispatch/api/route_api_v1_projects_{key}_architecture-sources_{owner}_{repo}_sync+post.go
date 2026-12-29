package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/projects/{key}/architecture-sources/{owner}/{repo}/sync",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightPath,
	Description: "Import one architecture source's model now; 200 carries its updated row (last_error set when the import failed), 409 SOURCE_ACCESS a credential or branch problem.",
	Handler:     (*server).syncArchitectureSource,
	// The installation that the source resolved again commits before the import does.
	Resumes:     true,
	GoingExempt: goingWriteNoToolYet,
	Successor:   successorIs(http.MethodPost, "/projects/{key}/architecture-syncs"),
	WriteClass:  scopeProject,
	Shape:       routeShape{Status: http.StatusOK, Response: model.ArchitectureSource{}},
})
