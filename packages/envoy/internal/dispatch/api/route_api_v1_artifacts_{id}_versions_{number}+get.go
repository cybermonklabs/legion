package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/artifacts/{id}/versions/{number}",
	Auth:    authAny,
	Description: "One version of a document, a file or an image. A named or settled document version answers as JSON; a file or an image version answers its bytes under its own content type, with Content-Disposition: attachment naming the artifact's name, -v<number> before the extension for an older version (report-v2.pdf), and Cache-Control: " + versionCacheControl + ". With ?download=true every kind answers Content-Disposition: attachment with that name and Cache-Control: private, no-cache, and a document answers its Markdown as text/markdown, its name ending in .md when the stored name has no Markdown extension. {number} is a version from 1 to 2147483647 (the largest the store holds), and any other is 400 INVALID_VERSION. A version's author carries proven: true only when the credential of every write that author made to the version proved it. With ?blocks=true a document version's JSON carries that version's typed blocks, each under the id its opening line writes, with byte ranges into the markdown of the same answer: the version as this build renders it." +
		"\n\n" +
		"For a version stored in the bucket, a failed bucket read gives 502 FILE_STORE_UNAVAILABLE. With no " +
		"configured bucket the v1 route gives 503 FILE_STORE_UNAVAILABLE.\n\n" +
		"File and image versions use Content-Disposition: attachment with the artifact's stored name. For an " +
		"older version, Dispatch adds -v<number> before the last extension, as in report-v2.pdf. If the name " +
		"has no period after its first character, Dispatch adds the suffix at the end, as in Makefile-v1 or " +
		".env-v1.\n\n" +
		"The response keeps the stored bytes and stored type unchanged, but versionAnswerType answers any " +
		"JavaScript MIME type as text/plain; charset=utf-8. This includes every JavaScript type in the MIME " +
		"Sniffing standard, even one part of a comma-separated list. With nosniff, a browser cannot run the " +
		"upload as a script under the page policy's script-src 'self'.\n\n" +
		"For file or image bytes without ?download=true, Dispatch sends Cache-Control: " + versionCacheControl +
		" and the bytes' SHA-256 as ETag. The bytes of a version do not change and " +
		"the route requires authentication. Document JSON and error responses carry no version cache header." +
		" A browser can still reuse a version response stored under a JavaScript type by an earlier build " +
		"for the immutable cache lifetime above without contacting Dispatch. A ?download=true response " +
		"requires revalidation before every use and receives text/plain; charset=utf-8 instead." +
		"\n\n" +
		"The web app's Download links use ?download=true. Only the exact value true selects a download. Every " +
		"kind then uses Content-Disposition: attachment and Cache-Control: private, no-cache. A browser " +
		"revalidates its copy so it can use the current name and version suffix. A document download is " +
		"Markdown with Content-Type: text/markdown; charset=utf-8, not JSON. The download name gets .md if it " +
		"has neither .md nor .markdown, ignoring case. A download gives the stored Markdown, as does a JSON " +
		"read without ?blocks=true.\n\n" +
		"Use exactly ?blocks=true on a document JSON read to include its typed blocks. Each block gives the " +
		"opening line's id, type, attributes, token and from and to byte offsets in the returned markdown. " +
		"The response member blocks holds the list. Each block also gives content_from and content_to, the " +
		"byte range of its content in the same markdown as the parser read its fence lines: from the start of " +
		"the line after its opening line to the end of the last line before its closing fence's line, or to its " +
		"end where no fence closes it, and content_from equals content_to where it holds no content line. " +
		"Dispatch renders the version with this build, then returns its matching sha256 and size. An element " +
		"this build cannot read gives 409 DOC_NEWER_CONTENT. Untyped blocks are not listed. Version blocks " +
		"have zero references and no embedding because those values belong to the live document.\n\n" +
		"A document JSON read that sent Dispatch-Trees: 1 also carries markdown_tree, the version as the " +
		"tree a reader is shown, and typed_blocks, the typed blocks of that tree in document order as the " +
		"installed schema reads them. Each gives the id its Markdown writes (empty where it writes none), " +
		"its type, and refs, left out when empty: every reference its block[] attributes hold, with the " +
		"attribute's name, the reference as written, the issue or the project it names where it names one, " +
		"primary (true only for an issue's primary document), the document's slug where primary is false, " +
		"the block id, and pin, the pinned version or 0 for none. A typed block that repeats the non-empty " +
		"id of one before it is not listed. An empty document answers an empty list. A version whose tree " +
		"Dispatch could not build, or part of which the strict read refuses and the tree shows as literal " +
		"text, carries no typed_blocks.",
	Handler:   (*server).getArtifactVersion,
	Successor: successorIs(http.MethodGet, "/artifacts/{id}/versions/{number}"),
	ID:        &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut a version made after the cut is 404, as JSON and as a download."},
	Shape: routeShape{
		Status: http.StatusOK, Response: artifactVersionText{}, Params: artifactVersionAsOfQuery{},
		Opaque:             "a file version answers that file's bytes under its own content type, or text/plain; charset=utf-8 where that type is a JavaScript type, named by Content-Disposition (serveFileVersion); with download=true a document version answers its Markdown as text/markdown; only a document version read without that parameter carries the JSON above",
		OpaqueContentTypes: []string{"application/octet-stream", "text/markdown"},
	},
})
