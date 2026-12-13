package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/artifacts/{id}/versions/{number}", Auth: authAny, Versions: onlyV2,
		Read: answersAtACut(declaredRead("GET /api/v1/artifacts/{id}/versions/{number}"), asOfVersionAtACut),
		Description: "One version of a document, a file or an image, of any owner. A named or settled document " +
			"version answers as JSON; a version storing bytes rather than Markdown (including an earlier file or " +
			"image version of a document later replaced by Markdown) answers as that file. For a version stored in " +
			"the file store, a failed read gives 502 FILE_STORE_UNAVAILABLE. A version with no row bytes and no " +
			"configured store gives 503 FILE_STORE_UNCONFIGURED. With a configured store, a missing object, " +
			"mismatched size or missing hash gives 500 FILE_MISSING. " +
			"File and image versions use Content-Disposition: attachment with the artifact's stored name. For an " +
			"older version, Dispatch adds -v<number> before the last extension, as in report-v2.pdf; if the name " +
			"has no period after its first character, Dispatch appends the suffix at the end, as in Makefile-v1 or " +
			".env-v1. Stored bytes and stored type are kept unchanged, but any JavaScript MIME type in the MIME " +
			"Sniffing standard (including one part of a comma-separated list) is answered as text/plain; " +
			"charset=utf-8 so with nosniff a browser cannot run the upload as a script under the page policy's " +
			"script-src 'self'. Without download=true, file and image bytes carry Cache-Control: " +
			versionCacheControl + " because version bytes never change and the route requires authentication; a " +
			"browser can still reuse a response cached under a JavaScript type from an earlier build for that " +
			"lifetime without contacting Dispatch. With download=true, every kind uses Content-Disposition: " +
			"attachment and Cache-Control: private, no-cache so a browser revalidates its copy for the current " +
			"name and version suffix. A JavaScript-typed file is then served as text/plain; charset=utf-8. " +
			"A document download is stored Markdown with " +
			"Content-Type: text/markdown; charset=utf-8, not JSON, and its filename gets .md when it has neither " +
			".md nor .markdown, ignoring case. On /api/v2, file bytes, image bytes and document Markdown downloads " +
			"carry a quoted ETag derived from the stored content hash (or stored Markdown), resolved filename and " +
			"response Content-Type, and answer 304 to a matching If-None-Match before reading from the file store. " +
			"Document JSON and error responses carry no version cache header. A version's author carries proven: " +
			"true only when the credential of every write that author made to the version proved it. A document " +
			"JSON read without include=blocks returns stored Markdown. With include=blocks, Dispatch renders the " +
			"version with this build, returns the matching sha256 and size, and adds blocks holding each typed " +
			"block's opening-line id, type, attributes, token, and from and to byte offsets in the returned " +
			"markdown. Untyped blocks are not listed, and version blocks have zero references and no embedding " +
			"because those belong to the live document. An element this build cannot read gives 409 " +
			"DOC_NEWER_CONTENT, and a tree outside the schema gives 409 DOC_SCHEMA. 404 VERSION_NOT_FOUND for a " +
			"number that names no version of the artifact, 404 ARTIFACT_NOT_FOUND.",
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
			documentNewerContentRefusal, documentOutsideSchemaRefusal,
			{Condition: apicode.FileBytesMissing, Code: apicode.FileMissing},
			{Condition: apicode.FileStoreNotConfigured, Code: apicode.FileStoreUnconfigured},
		},
	}
})
