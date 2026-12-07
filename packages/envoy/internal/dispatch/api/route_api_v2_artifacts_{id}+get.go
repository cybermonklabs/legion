package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/artifacts/{id}", Auth: authAny, Versions: onlyV2,
		Read: answersAtACut(artifactIncludeRead, "At a cut the route reads the artifact as it stood at the cut: its name, "+
			"its versions made by then, which latest_version and version_count count, and a document's approval at the cut. "+
			"include=text answers the markdown and the document token of the document's newest version at the cut, "+
			"and include=blocks the blocks of that version. "+asOfTypelessVersionV2AtACut+" "+asOfRemovedDocumentAtACut),
		Description: "Read one artifact, of any owner and any kind. " +
			artifactRowText + " " + artifactIncludeText + " 404 ARTIFACT_NOT_FOUND.",
		Handler:  s.getArtifactV2,
		Resource: "artifacts", Kind: kindItem, Key: "{id}",
		Query:    artifactReadV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: artifactV2{}},
		IDs:      v2DocumentIDs(),
		Refusals: cutDocumentRefusals(undeclaredKeyRefusal, documentMissingRefusal),
	}
})
