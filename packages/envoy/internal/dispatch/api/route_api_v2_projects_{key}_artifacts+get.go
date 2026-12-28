package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/artifacts", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight:        sightPath,
		Read:         artifactIncludeRead,
		VariesOnAsks: true,
		Description: "List a project's documents, files and images, oldest first: its own and its issues' " +
			"but the issues' specs. issue=none keeps the project's own, which no issue holds, and issue=<key> one issue's. " +
			artifactRowText + " slug=<slug or file name> keeps the artifacts at that slug and the documents of that " +
			"exact file name, of the owners the list holds: " +
			"one row for an owner that holds one, or more where one document's file name is another's slug " +
			"or documents share a file name. reference=<text> keeps standing artifacts of any kind whose id, slug or " +
			"file name equals the text, in the same order. With issue=none, these are exactly the matching rows of the " +
			"v1 unlinked=true list, with the same include_deleted value. A retired artifact is always left out of a " +
			"reference= result. name=<name> keeps the artifacts of that exact name, of every kind. " +
			"after=<created_at>,<id> keeps the artifacts of this order beyond that place: it is a place in the " +
			"order, not a row, so a page read this way leaves out no row when a row before it is deleted between " +
			"two reads, which offset cannot answer, and a cursor whose own row was deleted still names where to " +
			"carry on. A value that is not a timestamp and a uuid is 400 INVALID_QUERY. " +
			artifactIncludeText + " A deleted document is left out; " +
			"include_deleted=true lists it too, with its deleted_at and deleted_by and neither text nor blocks, whatever " +
			"include= asks, beside issue= or without it, and a value other than true or false is 400 INVALID_QUERY. " +
			includedPageLimitText(v2ArtifactList, projectArtifactsV2Query{}) + " 404 " +
			"PROJECT_NOT_FOUND for a project that does not exist.",
		Handler:  s.listProjectArtifactsV2,
		Resource: "artifacts", Kind: kindCollection, Key: "{id}",
		Query:         projectArtifactsV2Query{},
		List:          v2ArtifactList,
		Shape:         routeShape{Status: http.StatusOK, Response: artifactPage{}},
		DocumentOwner: documentOwnerProject,
		Refusals:      documentRefusals(listRefusals(projectMissingRefusal)...),
	}
})
