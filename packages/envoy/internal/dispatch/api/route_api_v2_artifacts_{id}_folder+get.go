package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/artifacts/{id}/folder", Auth: authAny,
		Read: readNoHistory,
		Description: "Read an artifact's current folder placement, determined by its standing incarnation's " +
			"newest in_folder statement. Answers folder_id and folder (both null at top level). " +
			"404 ARTIFACT_NOT_FOUND for an artifact that does not exist.",
		Handler:  s.getArtifactFolderV2,
		Resource: "folder", Kind: kindSingleton,
		Shape:    routeShape{Status: http.StatusOK, Response: artifactPlacementV2{}},
		IDs:      v2DocumentIDs(),
		Refusals: []apicode.Refusal{documentMissingRefusal},
	}
})
