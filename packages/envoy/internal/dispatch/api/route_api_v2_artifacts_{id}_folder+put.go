package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/artifacts/{id}/folder", Auth: authAny,
		Description: "Place an issue's standing artifact into a live folder of the same issue or move it back " +
			"to top level with folder_id null (the person scope). Preserves the document's identity, ref_key, " +
			"versions, comments and links, cures an owed document node before placement, and appends " +
			"artifact.placed when the placement changes; a no-op write appends nothing. Refuses non-issue " +
			"artifacts, retired or converted documents, another issue's folder, and addresses past 1,024 bytes " +
			"with 400 INVALID_FOLDER. 404 ARTIFACT_NOT_FOUND, 404 FOLDER_NOT_FOUND, 409 ISSUE_CLOSED.",
		Handler:  s.placeArtifactV2,
		Resource: "folder", Kind: kindSingleton,
		Body:        requestBody{Kind: bodyJSON, Type: placeArtifactInput{}},
		Shape:       routeShape{Status: http.StatusOK, Response: artifactPlacementV2{}},
		OAuthScopes: v2PersonScope,
		Scope:       scopeProject, ProjectOf: projectPathArtifact,
		IDs: v2DocumentIDs(),
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, documentMissingRefusal, issueClosedRefusal, folderMissingRefusal, folderInvalidRefusal,
		},
	}
})
