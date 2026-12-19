package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/artifacts/{id}/references", Auth: authAny, Versions: onlyV2,
		Read: declaredRead("GET /api/v1/artifacts/{id}/references"),
		Description: "The mentions of a document, by kind and id. direction=in (the default) lists the items that cite " +
			"the document or any of its current blocks, one row per visible citing item or document, " +
			"not the block in that source that contains the link. An ask can cite it from an option or answer. " +
			"direction=out lists its visible mentions, including links written in its blocks, but not blocks " +
			"of an ask, comment or message, which GET /api/v2/references lists. A block target retains its own " +
			"kind and to_id. artifact is the cited document's row, or for a block the row of the document that " +
			"currently contains it. limit 1 to 200 (default 50) and offset. " +
			"GET /api/v2/references reads the edge kinds of one node, a page by position. 404 ARTIFACT_NOT_FOUND.",
		Handler:  s.listArtifactReferencesV2,
		Resource: "references", Kind: kindCollection,
		Query:    artifactReferencesV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: page[artifactReferenceV2]{}},
		IDs:      v2DocumentIDs(),
		Refusals: listRefusals(documentMissingRefusal),
	}
})
