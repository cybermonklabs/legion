package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/artifacts/{id}/blocks/{block_id}", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read:  s.DeclaredRead("GET /api/v1/artifacts/{id}/blocks/{block_id}"),
		Description: "Where one block stands in the live document: its path from the top-level block down" +
			". block_id is the block's whole id " +
			"or a unique prefix of 8 characters or more, a hex digit and then hex digits and hyphens alone. 404 " +
			"BLOCK_NOT_FOUND for a block the live document does not hold, and for a prefix where the artifact is a " +
			"file or an image, which holds no block; 400 INVALID_INPUT for a file or an image with any other " +
			"block_id, 404 ARTIFACT_NOT_FOUND.",
		Handler:  (&Server{Server: s}).getArtifactBlockPathV2,
		Resource: "blocks", Kind: routing.KindItem, Key: "{block_id}",
		Shape: core.RouteShape{Status: http.StatusOK, Response: model.BlockPath{}},
		IDs: &routing.IDRoute{
			Kind: "artifact", Blocks: true, NotFound: apicode.ArtifactNotFound, BlockNotFound: apicode.BlockNotFound,
		},
		Refusals: core.DocumentRefusals(core.UndeclaredKeyRefusal, core.DocumentMissingRefusal, core.DocumentDeletedRefusal, documentkit.BlockMissingRefusal, core.ValueInvalidRefusal),
	}
})
