package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/artifacts", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		OwnerRules: []store.OwnerRule{store.OwnerActorFacts, store.OwnerBareKeyExistence, store.OwnerCitedTuples, store.OwnerLookupDocumentBlockAnchors, store.OwnerLookupOpenApprovalAsks, store.OwnerLookupOwnerWindows, store.OwnerReferenceRows, store.OwnerSessionProject},
		Read:       artifactIncludeRead,
		Description: "List an issue's documents, files and images, its spec among them, oldest first. " + artifactRowText +
			" " + artifactSlugText + " " + artifactIncludeText + " " + includedPageLimitText(v2ArtifactList, artifactListV2Query{}) +
			" {items, total, limit, offset}. 404 ISSUE_NOT_FOUND for an issue that does not exist.",
		Handler:  s.listIssueArtifactsV2,
		Resource: "artifacts", Kind: kindCollection, Key: "{id}",
		Query:         artifactListV2Query{},
		List:          v2ArtifactList,
		Shape:         routeShape{Status: http.StatusOK, Response: page[artifactV2]{}},
		DocumentOwner: documentOwnerIssue,
		Refusals:      documentRefusals(listRefusals(issueMissingRefusal)...),
	}
})
