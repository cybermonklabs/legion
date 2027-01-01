package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/artifacts/{id}/blocks/{block_id}", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read:  core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfNoHistoryForAPI, WriteNote: core.DocsCompactionNote},
		Description: "Where one block stands in the live document: its path from the top-level block down " +
			"(type, id, child index), and for a table block, row or cell the table's id, the row index (0 is the header), " +
			"the cell's column index, the text of the header cell drawn above it and the row's cells. block_id is the block's whole id " +
			"or a unique prefix of 8 characters or more, a hex digit and then hex digits and hyphens alone. 404 " +
			"BLOCK_NOT_FOUND for a block the live document does not hold, " +
			"400 NOT_DOCUMENT for a file or an image, 404 ARTIFACT_NOT_FOUND.",
		Handler:  (&Server{Server: s}).getArtifactBlockPathV2,
		Resource: "blocks", Kind: core.KindItemForAPI, Key: "{block_id}",
		Shape: core.RouteShape{Status: http.StatusOK, Response: model.BlockPath{}},
		IDs: &core.IdRoute{
			Kind: "artifact", Blocks: true, NotFound: apicode.ArtifactNotFound, BlockNotFound: apicode.BlockNotFound,
		},
		Refusals:    core.DocumentRefusals(core.UndeclaredKeyRefusal, core.DocumentMissingRefusal, core.DocumentDeletedRefusal, documentkit.BlockMissingRefusal, core.ArtifactNotDocumentRefusal),
		RefusalForm: core.RefusalProblem,
	}
})
