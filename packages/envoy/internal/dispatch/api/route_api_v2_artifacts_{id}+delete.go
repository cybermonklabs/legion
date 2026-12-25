package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodDelete, Pattern: "/artifacts/{id}", Auth: authAny, Versions: onlyV2,
		Sight:       sightPath,
		Description: artifactDeleteRouteDescription,
		Handler:     s.deleteArtifactV2,
		Resource:    "artifacts", Kind: kindItem, Key: "{id}",
		Body:  requestBody{Kind: bodyJSON, Type: actorInput{}, Optional: true},
		Shape: routeShape{Status: http.StatusNoContent},
		Scope: scopeProject, ProjectOf: projectPathArtifact,
		IDs:              v2DocumentIDs(),
		OAuthScopes:      v2PersonScope,
		OAuthAlternative: documentDeleteRule,
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, documentMissingRefusal, deletedKindRefusal, notDeletableRefusal, issueClosedRefusal,
			{Condition: apicode.ArtifactRemovalWithoutPersonScope, Code: apicode.OAuthScopeRequired},
			{Condition: apicode.ArtifactTouched, Code: apicode.ArtifactNotUntouched},
			{Condition: apicode.ProjectDocumentRemoved, Code: apicode.ArtifactProjectDocument},
			transactionPastBoundRefusal, commitPastBoundRefusal,
		},
	}
})
