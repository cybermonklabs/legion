package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/artifacts/{id}/references", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read:  s.DeclaredRead("GET /api/v1/artifacts/{id}/references"),
		Description: "The mentions of a document, by kind and id. direction=in (the default) lists the items that cite " +
			"it, one row per citing item, " +
			"an ask citing it from an option or an answer among them; " +
			"direction=out the items it cites, but a block of an ask, a comment or a message, " +
			"which GET /api/v2/references lists; artifact is the cited document's row, or for a cited block the row of " +
			"the document that holds it. limit 1 to 200 (default 50) and offset. " +
			"GET /api/v2/references reads the edge kinds of one node, a page by position. 404 ARTIFACT_NOT_FOUND.",
		Handler:  (&Server{Server: s}).listArtifactReferencesV2,
		Resource: "references", Kind: routing.KindCollection,
		Query:       artifactReferencesV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[artifactReferenceV2]{}},
		IDs:         documentkit.V2DocumentIDs(),
		Refusals:    core.ListRefusals(core.DocumentMissingRefusal),
		RefusalForm: routing.RefusalProblem,
	}
})
