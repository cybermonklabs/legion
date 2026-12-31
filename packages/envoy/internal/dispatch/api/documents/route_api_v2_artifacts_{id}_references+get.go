package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/artifacts/{id}/references", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read:  core.ReadNoHistory,
		Description: "The mentions of a document, by kind and id. direction=in (the default) lists the items that cite " +
			"it or any of its current blocks, one row per citing item and not the block that holds the link, " +
			"an ask citing it from an option or an answer among them; " +
			"direction=out the items it cites, but a block of an ask, a comment or a message, " +
			"which GET /api/v2/references lists; a cited block keeps its own kind and id; artifact is the cited document's row, or for a " +
			"cited block the row of the document that holds it, while that document still does. limit 1 to 200 (default 50) and offset. " +
			"GET /api/v2/references reads the edge kinds of one node, a page by position. 404 ARTIFACT_NOT_FOUND.",
		Handler:  (&Server{Server: s}).listArtifactReferencesV2,
		Resource: "references", Kind: core.KindCollectionForAPI,
		Query:       artifactReferencesV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[artifactReferenceV2]{}},
		IDs:         core.V2DocumentIDs(),
		Refusals:    core.ListRefusals(core.DocumentMissingRefusal),
		RefusalForm: core.RefusalProblem,
	}
})
