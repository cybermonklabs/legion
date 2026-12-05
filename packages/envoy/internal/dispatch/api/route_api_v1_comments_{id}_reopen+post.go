package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/comments/{id}/reopen",
	Caller:      callerRule{Kind: callerPerson},
	OwnerRules:  []store.OwnerRule{store.OwnerActorFacts, store.OwnerBareKeyExistence, store.OwnerCitedTuples, store.OwnerIssueAncestors, store.OwnerReferenceRows, store.OwnerSessionProject},
	Description: "Reopen a resolved comment thread.",
	Handler:     (*server).reopenComment,
	Successor:   successorIs(http.MethodPut, "/comments/{id}/state"),
	WriteClass:  scopeProject,
	ID:          &idRoute{Kind: "comment", NotFound: apicode.NotFound},
	Shape:       routeShape{Status: http.StatusOK, Response: shapedComment{}},
})
