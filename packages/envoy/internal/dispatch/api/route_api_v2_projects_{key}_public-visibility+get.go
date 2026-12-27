package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: projectPublicVisibilityPattern, Auth: authBearer, Versions: onlyV2,
		Sight: sightPath, PublicVisibilityReadersReach: true, NoSession: true, NoQuery: true,
		Description: "Read only whether the exact requested project is currently public. " +
			"Only an exact issuer and principal listed in DISPATCH_PROJECT_VISIBILITY_READERS may call this route. " +
			"Explicit STS issuers match the verified stable role, not the JWT subject. Missing, preparing and private projects all answer private. " +
			"No query is accepted. Unlisted verified service tokens receive 401 UNAUTHORIZED; other authenticated callers receive " +
			"403 PROJECT_VISIBILITY_READER_REQUIRED if they see the project, or 404 PROJECT_NOT_FOUND if they do not.",
		Handler:  s.getProjectPublicVisibility,
		Read:     readNoHistory,
		Shape:    routeShape{Status: http.StatusOK, Response: projectPublicVisibility{}, NoETag: "Every classification reads current project authority."},
		Resource: "public-visibility", Kind: kindSingleton,
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, projectMissingRefusal, projectVisibilityReaderRefusal},
	}
})
