package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/artifacts/{id}/versions/{number}/page", Auth: authAny, Versions: onlyV2,
		Sight:       sightPath,
		Read:        declaredRead("GET /api/v1/artifacts/{id}/versions/{number}"),
		Description: "Read one file version as sandboxed HTML inside a same-origin frame, or as a binary attachment outside a frame. The answer carries a sandbox and frame-ancestors policy, private revalidation, and no referrer. A Markdown document version is refused.",
		Handler:     s.getArtifactPageV2,
		Resource:    "page", Kind: kindBytes,
		Shape: routeShape{Status: http.StatusOK, Opaque: "File bytes with a sandbox policy", OpaqueContentTypes: []string{"application/octet-stream", "text/html"}},
		IDs:   v2DocumentIDs(),
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, documentMissingRefusal, documentDeletedRefusal, versionMissingRefusal, fileStoreDownRefusal,
			{Condition: apicode.FileBytesMissing, Code: apicode.FileMissing},
			{Condition: apicode.FileStoreNotConfigured, Code: apicode.FileStoreUnconfigured},
			{Condition: apicode.VersionHoldsMarkdown, Code: apicode.NotAPage},
		},
	}
})
