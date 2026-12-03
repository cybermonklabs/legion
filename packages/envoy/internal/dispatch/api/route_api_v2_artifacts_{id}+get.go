package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/artifacts/{id}", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		OwnerRules: []store.OwnerRule{store.OwnerActorFacts, store.OwnerBareKeyExistence, store.OwnerCitedTuples, store.OwnerLookupDocumentBlockAnchors, store.OwnerLookupOpenApprovalAsks, store.OwnerLookupOwnerWindows, store.OwnerReferenceRows, store.OwnerSessionProject},
		Read:       artifactIncludeRead,
		Description: "Read one artifact, of any owner and any kind. " +
			artifactRowText + " " + artifactIncludeText + " 404 ARTIFACT_NOT_FOUND.",
		Handler:  s.getArtifactV2,
		Resource: "artifacts", Kind: kindItem, Key: "{id}",
		Query:    artifactReadV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: artifactV2{}},
		IDs:      v2DocumentIDs(),
		Refusals: documentRefusals(undeclaredKeyRefusal, documentMissingRefusal),
	}
})
