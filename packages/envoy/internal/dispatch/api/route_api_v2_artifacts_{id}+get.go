package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/artifacts/{id}", Auth: authAny, Versions: onlyV2,
		Read: answersAtACut(artifactIncludeRead, "At a cut the route reads the artifact as it stood at the cut: its name, "+
			"its versions made by then, which latest_version and version_count count, and a document's approval at the cut. "+
			"Both retired and Dispatch-Document-Retired use the retirement record at that cut, not its current state. "+
			"include=text answers the markdown and the document token of the document's newest version at the cut, "+
			"and include=blocks the blocks of that version. "+asOfTypelessVersionV2AtACut+" "+asOfRemovedDocumentAtACut),
		VariesOnAsks: true,
		Description: "Read one artifact, of any owner and any kind. " +
			artifactRowText + " " + artifactIncludeText +
			" A successful retired-document read carries Dispatch-Document-Retired: ?1, including a 304. " +
			"A standing-document read or a refusal carries no retirement header. " +
			"Writes of a retired document's text are refused: 409 DECISIONS_ARE_NODES for an issue's decisions document " +
			"and 409 DOCUMENT_RETIRED for any other. A rename writes only the name, and Dispatch takes it. " +
			"Version sizes, including latest_version_size, count stored UTF-8 bytes of Markdown, or bytes of a file or image. " +
			"Version rows, version write responses and events also report size. Metadata reads use the stored row's length, " +
			"without rendering Markdown or reading document history. " +
			"At present, with include=text or include=blocks, a stored tree outside the Proof schema gives 409 DOC_SCHEMA. " +
			"An unknown element gives 409 DOC_NEWER_CONTENT. An unloadable durable history gives 409 DOCUMENT_UNLOADABLE. " +
			"At a cut, these includes read the newest stored version, not live history. " +
			"An unread element in that version is 409 DOC_NEWER_CONTENT when blocks are requested or its ask attributes must be read. " +
			"Stored Markdown with no ask block remains readable with include=text alone. 404 ARTIFACT_NOT_FOUND.",
		Handler:  s.getArtifactV2,
		Resource: "artifacts", Kind: kindItem, Key: "{id}",
		Query:    artifactReadV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: artifactV2{}},
		IDs:      v2DocumentIDs(),
		Refusals: cutDocumentRefusals(undeclaredKeyRefusal, documentMissingRefusal, documentDeletedRefusal),
	}
})
