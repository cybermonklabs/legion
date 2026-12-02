package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/artifacts/{id}/references", Auth: authAny, Versions: onlyV2,
		Read: declaredRead("GET /api/v1/artifacts/{id}/references"),
		Description: "The mentions of a document, by kind and id. direction=in (the default) lists the items that cite " +
			"it, one row per citing item, " +
			"an ask citing it from an option or an answer among them; " +
			"direction=out the items it cites, but a block of an ask, a comment or a message, " +
			"which GET /api/v2/references lists; artifact is the cited document's row, or for a cited block the row of " +
			"the document that holds it. limit 1 to 200 (default 50) and offset. " +
			"With direction=in, an image's answer carries screenshots beside the page, whole: each check result whose " +
			"screenshots name the image, a result recorded on its issue or one whose check is that issue's, newest " +
			"first, each {result_id, issue_key, check_issue_key, check_block_id, ref, screenshot}, ref the " +
			"dispatch:// reference of the check block and screenshot the image as the result names it; [] where none " +
			"does. It is absent with direction=out and on any other kind, which no result names. A file or an image a " +
			"delete took is answered as it was live. " +
			"GET /api/v2/references reads the edge kinds of one node, a page by position. 404 ARTIFACT_NOT_FOUND.",
		Handler:  s.listArtifactReferencesV2,
		Resource: "references", Kind: kindCollection,
		Query:    artifactReferencesV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: artifactReferencesV2{}},
		IDs:      v2DocumentIDs(),
		Refusals: listRefusals(documentMissingRefusal),
	}
})
