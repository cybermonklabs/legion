package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/artifacts/{id}/references", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		OwnerRules: []store.OwnerRule{store.OwnerLookupAskEditEvents, store.OwnerLookupBlockRefsBySource},
		Read:       declaredRead("GET /api/v1/artifacts/{id}/references"),
		Description: "The mentions of a document, by kind and id. direction=in (the default) lists the items that cite " +
			"it, one row per citing item, " +
			"an ask citing it from an option or an answer among them; " +
			"direction=out the items it cites, but a block of an ask, a comment or a message, " +
			"which GET /api/v2/references lists; artifact is the cited document's row, or for a cited block the row of " +
			"the document that holds it. limit 1 to 200 (default 50) and offset. " +
			"GET /api/v2/references reads the edge kinds of one node, a page by position. 404 ARTIFACT_NOT_FOUND.",
		Handler:  s.listArtifactReferencesV2,
		Resource: "references", Kind: kindCollection,
		Query:    artifactReferencesV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: page[artifactReferenceV2]{}},
		IDs:      v2DocumentIDs(),
		Refusals: listRefusals(documentMissingRefusal),
	}
})
