package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/artifacts/{id}/rebuild",
	Auth:        authAny,
	Description: "Rebuild a document history ygo cannot load from its latest saved markdown; a live document is 409 DOCUMENT_LIVE and one that loads is 409 DOCUMENT_LOADS, whether or not it is retired. A retired document whose history does not load, which takes no new text, is 409 DOCUMENT_RETIRED and writes nothing; it is 409 DECISIONS_ARE_NODES instead where it is an issue's decisions document: a decision is a `decision` block in the spec. Supplied markdown for a document of an issue room that names a block id another fragment's latest version holds is 400 INVALID_MARKDOWN, naming the id and that document, and writes nothing. Supplied markdown that adds a requirement block to an issue that is a view on its ancestor's spec, the view_of GET /api/v1/issues/{key}/tree answers, is 409 REQUIREMENT_BELONGS_TO_ANCESTOR, naming that ancestor, and writes nothing, as an upload or an edit of the document is.",
	Handler:     (*server).rebuildArtifact,
	Successor:   successorIs(http.MethodPost, "/artifacts/{id}/rebuilds"),
	WriteClass:  scopeProject,
	ID:          &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	OAuthScopes: routeScopeSet{model.ScopePerson},
	Shape: routeShape{
		Status: http.StatusOK, Response: docs.RebuildReport{}, Request: rebuildArtifactInput{},
	},
})
