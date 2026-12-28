package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerReadsVersionAddress},
		Method:     http.MethodGet, Pattern: "/artifacts/{id}/versions", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightPath,
		Read:  readNoHistory,
		Description: "List an artifact's versions: " +
			"no markdown; token is a file's or a picture's version token, which an upload replacing " +
			"that version names as its precondition, and a document's version carries none. sort=number (the default, " +
			"oldest first) or -number. limit 1 to 200 (default 50) and offset. GET " +
			"/api/v2/artifacts/{id}/versions/{number} reads one. A conversation file lists only the versions " +
			"the caller may read, even when its newest version belongs to another writer. 404 ARTIFACT_NOT_FOUND.",
		Handler:  s.listArtifactVersionsV2,
		Resource: "versions", Kind: kindCollection, Key: "{number}",
		Query:    artifactVersionsV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: page[model.Version]{}},
		IDs:      v2DocumentIDs(),
		Refusals: listRefusals(documentMissingRefusal, documentDeletedRefusal),
	}
})
