package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/artifacts", Auth: authAny, Versions: onlyV2,
		Read: answersAtACut(artifactIncludeRead, "At a cut the route lists the documents, files and images that the issue held then, "+
			"and slug= those at that slug or of that standing file name then. Retirement filtering and each row's retired member "+
			"use the retirement record at that cut. "+asOfDocumentListV2AtACut+" An issue made after the cut is 404 ISSUE_NOT_FOUND.",
			"include=text"),
		VariesOnAsks: true,
		Description: "List an issue's documents, files and images, its spec among them, oldest first. " + artifactRowText +
			" " + artifactSlugText + " " + artifactIncludeText + " A deleted document is left out; include_deleted=true " +
			"lists it too, with its deleted_at and deleted_by and neither text nor blocks, whatever include= asks, and a " +
			"value other than true or false is 400 INVALID_QUERY. " + includedPageLimitText(v2ArtifactList, artifactListV2Query{}) +
			" {items, total, limit, offset}. A collection carries no Dispatch-Document-Retired header. " +
			"404 ISSUE_NOT_FOUND for an issue that does not exist.",
		Handler:  s.listIssueArtifactsV2,
		Resource: "artifacts", Kind: kindCollection, Key: "{id}",
		Query:         artifactListV2Query{},
		List:          v2ArtifactList,
		Shape:         routeShape{Status: http.StatusOK, Response: page[artifactV2]{}},
		DocumentOwner: documentOwnerIssue,
		Refusals:      cutDocumentRefusals(listRefusals(issueMissingRefusal)...),
	}
})
