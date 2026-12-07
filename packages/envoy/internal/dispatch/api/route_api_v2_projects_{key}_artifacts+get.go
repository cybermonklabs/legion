package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/artifacts", Auth: authAny, Versions: onlyV2,
		Read: answersAtACut(artifactIncludeRead, "At a cut the route lists the documents, files and images that the project held then, "+
			"its own and its issues' but the issues' specs, issue=none its own, and slug= those at that slug or of that file name then. "+
			asOfDocumentListV2AtACut+" A project made after the cut is 404 PROJECT_NOT_FOUND.",
			"include=text", "issue=<value>"),
		Description: "List a project's documents, files and images, oldest first: its own and its issues' " +
			"but the issues' specs. issue=none keeps the project's own, which no issue holds, and issue=<key> one issue's. " +
			artifactRowText + " slug=<slug or file name> keeps the artifacts at that slug and the documents of that " +
			"exact file name, of the owners the list holds: " +
			"one row for an owner that holds one, or more where one document's file name is another's slug " +
			"or documents share a file name. " + artifactIncludeText + " " +
			includedPageLimitText(v2ArtifactList, projectArtifactsV2Query{}) + " 404 " +
			"PROJECT_NOT_FOUND for a project that does not exist.",
		Handler:  s.listProjectArtifactsV2,
		Resource: "artifacts", Kind: kindCollection, Key: "{id}",
		Query:         projectArtifactsV2Query{},
		List:          v2ArtifactList,
		Shape:         routeShape{Status: http.StatusOK, Response: page[artifactV2]{}},
		DocumentOwner: documentOwnerProject,
		Refusals:      cutDocumentRefusals(listRefusals(projectMissingRefusal)...),
	}
})
