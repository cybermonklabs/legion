package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/artifacts/{id}/_test/remove",
	Auth:        authAny,
	Sight:       sightPath,
	Description: "Test hook: physically remove an artifact of an issue that the test itself made - a document it wrote in, or a file or picture it uploaded - which DELETE /api/v1/artifacts/{id} keeps for its restore or refuses (the person scope): under the issue's owner lock and the document's room lock it clears the artifact's rows, states the artifact's graph node gone and, for a document, each of its block nodes gone, keeping the supertag it holds, and each link and each copied_from out of those blocks retracted, states every lens on the artifact gone, appends artifact.removed on the issue under which those statements stand, and closes the editor rooms. It answers 204 and leaves no row behind; the issue's spec and a document that plays a role are 409 ARTIFACT_NOT_UNTOUCHED, a project's document 400 ARTIFACT_PROJECT_DOCUMENT, an artifact of an agent's conversation 400 ARTIFACT_AGENT_OWNED, a closed issue's 409 ISSUE_CLOSED, a document its delete marked 410 ARTIFACT_DELETED, and an id nothing carries 404 ARTIFACT_NOT_FOUND.",
	Handler:     (*server).removeTestArtifact,
	TestHook:    true,
	WriteClass:  scopeProject,
	ID:          &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	OAuthScopes: routeScopeSet{model.ScopePerson},
	Shape:       routeShape{Status: http.StatusNoContent},
})
