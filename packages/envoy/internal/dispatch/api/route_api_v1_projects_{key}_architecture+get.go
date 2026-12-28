package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/projects/{key}/architecture",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightPath,
	OwnerRules:  []store.OwnerRule{store.OwnerReadsIssueInheritance},
	Description: "A project's component tree with the work attached: its sources' sync bookkeeping, each component with its source repository, per-component counts and issue rows, plus unassigned, not-architectural, and retired-link issues; 404 SOURCE_NOT_FOUND without a source.",
	Handler:     (*server).getArchitectureTree,
	Successor:   successorIs(http.MethodGet, "/projects/{key}/architecture"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: architectureTreeRead{}},
})
