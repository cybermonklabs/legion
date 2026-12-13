package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/artifacts/{id}/versions/{number}", Auth: authAny, Versions: onlyV2,
		Read: declaredRead("GET /api/v1/artifacts/{id}/versions/{number}"),
		Description: "One version of a document, a file or an image, of any owner. A document version answers as JSON" +
			"; a file or an image version answers " +
			"its bytes under its own content type, or text/plain; charset=utf-8 where that type is a JavaScript type, " +
			"so no upload runs as a script (a browser may still reuse unasked, for up to a year, a copy it stored " +
			"under a JavaScript type from an earlier release, but not a download=true copy, which it asks for " +
			"again), with Content-Disposition: attachment naming the artifact's name, " +
			"-v<number> before the extension for an older version (report-v2.pdf), and Cache-Control: private, " +
			"max-age=31536000, immutable. download=true answers with Content-Disposition: attachment under that " +
			"name and Cache-Control: private, no-cache, and a document as its Markdown, text/markdown, its name ending in " +
			".md when the stored name has no Markdown extension. A version's author carries proven: true only when the " +
			"credential of every write that author made to the version proved it. include=blocks adds to a document " +
			"version's JSON that version's typed blocks, each under the id its opening line writes, with byte ranges into " +
			"the markdown of the same answer: the version as this build renders it. 404 VERSION_NOT_FOUND for a number " +
			"that names no version of it, 404 ARTIFACT_NOT_FOUND. A doc version with a retained size, " +
			"NULL or text/markdown MIME, and no Markdown, bytes or hash is 409 DOCUMENT_BODY_ABSENT. " +
			"File-era, unknown and hash-bearing rows keep their file-store refusals, including 503 FILE_STORE_UNCONFIGURED with no store. " +
			"DOCUMENT_BODY_ABSENT precedes If-None-Match. With test hooks enabled and no file store, a file version " +
			"without bytes is also refused before If-None-Match. Otherwise a matching file ETag returns 304 before " +
			"the store is asked; an unmatched read keeps its file-store refusal.",
		Handler:  s.getArtifactVersionV2,
		Resource: "versions", Kind: kindBytes, Key: "{number}",
		Query: artifactVersionV2Query{},
		Shape: routeShape{
			Status: http.StatusOK, Response: artifactVersionText{},
			Opaque: "a file version answers that file's bytes under its own content type, or text/plain; charset=utf-8 where that type is a JavaScript type, named by Content-Disposition (serveFileVersion); with download=true a document version answers its Markdown as text/markdown; only a document version read without that parameter carries the JSON above",
			// A file's own content type is any type: `*/*`, the media range OpenAPI keys such
			// an answer by.
			OpaqueContentTypes: []string{"*/*", "text/markdown"},
		},
		IDs: v2DocumentIDs(),
		// include=blocks parses the version (docs.VersionBlocks), and writeHandlerError names
		// its refusal: an element a newer build wrote, or another tree outside the schema. The
		// route never reaches the document service.
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, documentMissingRefusal, documentDeletedRefusal, versionMissingRefusal, fileStoreDownRefusal,
			documentNewerContentRefusal, documentOutsideSchemaRefusal, documentBodyAbsentRefusal,
			{Condition: apicode.FileBytesMissing, Code: apicode.FileMissing},
			{Condition: apicode.FileStoreNotConfigured, Code: apicode.FileStoreUnconfigured},
		},
	}
})
