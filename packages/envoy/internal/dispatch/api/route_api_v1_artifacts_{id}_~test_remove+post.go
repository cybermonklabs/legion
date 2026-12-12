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
	Description: "Test hook: remove an artifact of an issue that the test itself made - a document it wrote in, or a file or picture it uploaded - through the removal DELETE /api/v1/artifacts/{id} runs, without its untouched checks (the person scope): the same locks, the rows cleared, the artifact's graph node stated gone, artifact.removed appended on the issue and the editor rooms closed, and besides, for a document written in, each of its block nodes stated gone, keeping the supertag it holds, and each link and each copied_from out of those blocks retracted under the same event. It answers 204 and leaves no row behind; the issue's spec and a document that plays a role are 409 ARTIFACT_NOT_UNTOUCHED, a project's document is 400 ARTIFACT_PROJECT_DOCUMENT, an artifact of an agent's conversation 400 ARTIFACT_AGENT_OWNED, a closed issue's 409 ISSUE_CLOSED, and an id nothing carries 404 ARTIFACT_NOT_FOUND.",
	Handler:     (*server).removeTestArtifact,
	TestHook:    true,
	WriteClass:  scopeProject,
	ID:          &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	OAuthScopes: routeScopeSet{model.ScopePerson},
	Shape:       routeShape{Status: http.StatusNoContent},
})

// removeTestArtifact is POST /api/v1/artifacts/{id}/_test/remove: a browser test whose timed act
// uploads a file or a document in every run removes that upload once the act is read, so the next
// run finds the page as the first one did, and DELETE removes only a document that is still
// untouched. It runs the one removal of an artifact (runArtifactRemoval) without the untouched
// tests, so the rows, the artifact's graph node, the event and the rooms go as DELETE takes them,
// a written document's block nodes are stated gone, each keeping the supertag it holds, and the
// links and the copied_from tuples out of them retracted under the same event, and a page showing
// the issue reads the removal from its live socket as it reads DELETE's.
func (s *server) removeTestArtifact(w http.ResponseWriter, r *http.Request) {
	s.runArtifactRemoval(w, r, false)
}
