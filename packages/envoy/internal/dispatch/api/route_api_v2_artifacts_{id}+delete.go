package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodDelete, Pattern: "/artifacts/{id}", Caller: callerRule{Kind: callerArtifactDelete}, Versions: onlyV2,
		Sight:       sightPath,
		Description: artifactDeleteRouteDescription + permanentArtifactRemovalDescription,
		Handler:     s.deleteArtifactV2,
		Resource:    "artifacts", Kind: kindItem, Key: "{id}",
		Body:  requestBody{Kind: bodyJSON, Type: actorInput{}, Optional: true},
		Shape: routeShape{Status: http.StatusNoContent},
		Scope: scopeProject, ProjectOf: projectPathArtifact,
		IDs: v2DocumentIDs(),
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, documentMissingRefusal, deletedKindRefusal, notDeletableRefusal, issueClosedRefusal,
			{Condition: apicode.ArtifactRemovalWithoutPersonScope, Code: apicode.OAuthScopeRequired},
			{Condition: apicode.ArtifactTouched, Code: apicode.ArtifactNotUntouched},
			{Condition: apicode.ProjectDocumentRemoved, Code: apicode.ArtifactProjectDocument},
			transactionPastBoundRefusal, commitPastBoundRefusal,
		},
	}
})
