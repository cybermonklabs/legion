package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/artifacts/{id}/versions/{number}", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read:  s.DeclaredRead("GET /api/v1/artifacts/{id}/versions/{number}"),
		Description: "One version of a document, a file or an image, of any owner. A document version answers as JSON" +
			"; a file or an image version answers " +
			"its bytes under its own content type, or text/plain; charset=utf-8 where that type is a JavaScript type, " +
			"so no upload runs as a script (a browser may still reuse unasked, for up to a year, a copy it stored " +
			"under a JavaScript type from an earlier release, but not a download=true copy, which it asks for " +
			"again), with Content-Disposition: attachment naming the artifact's name, " +
			"-v<number> before the extension for an older version (report-v2.pdf). Successful answers, including 304, " +
			"carry Cache-Control: private, no-cache so each use revalidates the request's caller. All answers vary on " +
			"Authorization, Cookie, X-Dispatch-User and X-Goog-IAP-JWT-Assertion, beside their other Vary fields. " +
			"Caller-bearing errors carry private, no-store unless they already prohibit storage. download=true answers " +
			"with Content-Disposition: attachment under that name, and a document as its Markdown, text/markdown, " +
			"its name ending in .md when the stored name has no Markdown extension. A version's author carries proven: true only when the " +
			"credential of every write that author made to the version proved it. include=blocks adds to a document " +
			"version's JSON that version's typed blocks, each under the id its opening line writes, with byte ranges into " +
			"the markdown of the same answer: the version as this build renders it. With include=blocks, " +
			"task-identities=true also adds block_id to plan_task blocks only: the graph address plus @ and " +
			"the first version of the task's uninterrupted run up to the requested version. from_byte=N answers a file or an " +
			"image version's bytes from byte N on, none where N is at or past its end, under an ETag of that part alone; " +
			"a document version answers as without it. 404 VERSION_NOT_FOUND for a number " +
			"that names no version of it, 404 ARTIFACT_NOT_FOUND.",
		Handler:  (&Server{Server: s}).getArtifactVersionV2,
		Resource: "versions", Kind: routing.KindBytes, Key: "{number}",
		Query: artifactVersionV2Query{},
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: ArtifactVersionText{},
			Opaque:             "a file version answers that file's bytes under its own content type, or text/plain; charset=utf-8 where that type is a JavaScript type, named by Content-Disposition (serveFileVersion); with download=true a document version answers its Markdown as text/markdown; only a document version read without that parameter carries the JSON above",
			OpaqueContentTypes: []string{"*/*", "text/markdown"},
		},
		IDs: documentkit.V2DocumentIDs(),
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.DocumentMissingRefusal, core.DocumentDeletedRefusal, documentkit.VersionMissingRefusal, FileStoreDownRefusal,
			core.DocumentNewerContentRefusal, core.DocumentOutsideSchemaRefusal,
			{Condition: apicode.FileBytesMissing, Code: apicode.FileMissing},
			{Condition: apicode.FileStoreNotConfigured, Code: apicode.FileStoreUnconfigured},
		},
		RefusalForm: routing.RefusalProblem,
		Deadline:    artifactVersionReadBound,
	}
})
