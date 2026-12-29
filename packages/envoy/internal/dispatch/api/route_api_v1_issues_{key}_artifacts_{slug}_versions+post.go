package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	OwnerRules:  []store.OwnerRule{store.OwnerFiltersIssueKeys, store.OwnerJudgesSpecForm, store.OwnerWalksIssueTree, store.OwnerWritesTextReferences, store.OwnerMaintainsDocumentAnchors, store.OwnerMaintainsDocumentWork, store.OwnerStatesDerivedGraph},
	Method:      http.MethodPost,
	Pattern:     "/api/v1/issues/{key}/artifacts/{slug}/versions",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightPath,
	Description: "Name the current version of an issue document, by slug or unambiguous filename. A retired document, which only its slug finds, is 409 DOCUMENT_RETIRED, and the issue's decisions document once it is retired 409 DECISIONS_ARE_NODES, as POST /api/v1/artifacts/{id}/versions answers them.",
	Handler:     (*server).createNamedVersion,
	GoingExempt: goingWriteNoToolYet,
	Successor:   deletedFor(http.MethodPost, "/artifacts/{id}/versions"),
	WriteClass:  scopeProject,
	Shape: routeShape{
		Status: http.StatusCreated, Response: model.Version{}, Request: createVersionInput{},
	},
})
