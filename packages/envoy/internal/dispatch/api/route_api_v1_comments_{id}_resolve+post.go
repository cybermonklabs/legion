package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	OwnerRules: []store.OwnerRule{store.OwnerFiltersIssueKeys, store.OwnerJudgesSpecForm, store.OwnerMaintainsDocumentAnchors, store.OwnerMaintainsDocumentWork, store.OwnerStatesDerivedGraph, store.OwnerWalksIssueTree, store.OwnerWritesTextReferences},
	Method:     http.MethodPost, Pattern: "/api/v1/comments/{id}/resolve", Auth: authAny,
	Sight:           sightPath,
	Description:     "Resolve a comment thread.",
	Handler:         (*server).resolveComment,
	Successor:       successorIs(http.MethodPut, "/comments/{id}/state"),
	WriteClass:      scopeProject,
	Delegation:      delegationResolve,
	DelegationState: "resolved",
	ID:              &idRoute{Kind: "comment", NotFound: apicode.NotFound},
	Shape:           routeShape{Status: http.StatusOK, Response: shapedComment{}, Request: actorInput{}, OptionalRequest: true},
})
