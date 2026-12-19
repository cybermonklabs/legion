package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/specsource"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/projects/{key}/spec-sources/{owner}/{repo}", Auth: authAny, Versions: onlyV2,
		Description: "Name a repository a spec source of a project, the repository whose approved spec of The Spec the " +
			"project holds, or change the branch of the one it is, a bearer naming its session in actor, after proving " +
			"the GitHub App can read it and that branch is the name of a branch it has; a missing branch, a commit SHA, a " +
			"relative ref (main~1, HEAD) or a refs/ path is 409 SOURCE_ACCESS naming the value and the repository, as a " +
			"credential problem is, and nothing is written. A source stays on until it is removed. Moving a source to " +
			"another branch can take the repository's issues out of the person gate, so it needs the person scope (403 " +
			"OAUTH_SCOPE_REQUIRED otherwise); naming a new source needs none. A source records who named it and not who " +
			"set its branch, so a save of the branch a source already has, by any caller, answers the source as it stands " +
			"and writes nothing, the access check included; every other save appends settings.spec_source.updated. " +
			"Answers 200 the source. A blank branch and a repository that is not owner/name are 400 SOURCE_INPUT; 404 " +
			"PROJECT_NOT_FOUND for a project that does not exist.",
		Handler:  s.putSpecSourceV2,
		Resource: "spec-sources", Kind: kindItem, Key: "{owner}/{repo}",
		Body:  requestBody{Kind: bodyJSON, Type: putSpecSourceInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: specsource.SpecSource{}},
		Scope: scopeProject, ProjectOf: projectPathProject,
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, projectMissingRefusal, sourceInputRefusal, sourceUnreadableRefusal, specSourceMoveRefusal,
		},
	}
})
