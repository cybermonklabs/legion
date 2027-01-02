package artifacts

import (
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// VersionReadBound is how long the read of a version may take.
const VersionReadBound = 100 * time.Second

// ReadVersion is GET /api/v2/artifacts/{id}/versions/{number}.
var ReadVersion = routing.Declare(Operations, routing.Operation[VersionInput, VersionAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/artifacts/{id}/versions/{number}",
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
			"the first version of the task's uninterrupted run up to the requested version. 404 VERSION_NOT_FOUND for a number " +
			"that names no version of it, 404 ARTIFACT_NOT_FOUND.",
	},
	Policy: routing.Policy{
		Caller:   routing.Caller{Kind: routing.CallerSignedIn},
		Versions: routing.OnlyV2,
		Sight:    routing.SightPath,
		Read: routing.Read{
			Writes: routing.ReadWritesNothing, AsOf: routing.AsOfAnswers,
			AtACut: "At a cut a version made after the cut is 404 VERSION_NOT_FOUND, as JSON and as a download. " + wirekit.AsOfRemovedDocumentAtACut,
		},
		Resource: "versions",
		Kind:     routing.KindBytes,
		Key:      "{number}",
		IDs:      &routing.IDRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
		Refusals: wirekit.StoredVersionRefusals(
			apicode.Refusal{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown},
			wirekit.ValueInvalidRefusal,
			wirekit.DocumentMissingRefusal,
			wirekit.DocumentDeletedRefusal,
			apicode.Refusal{Condition: apicode.VersionMissing, Code: apicode.VersionNotFound},
			apicode.Refusal{Condition: apicode.FileStoreDown, Code: apicode.FileStoreUnavailable},
			apicode.Refusal{Condition: apicode.FileBytesMissing, Code: apicode.FileMissing},
			apicode.Refusal{Condition: apicode.FileStoreNotConfigured, Code: apicode.FileStoreUnconfigured}),
		Deadline: VersionReadBound,
	},
	Answers: routing.AnswerForm{
		Opaque:             "a file version answers that file's bytes under its own content type, or text/plain; charset=utf-8 where that type is a JavaScript type, named by Content-Disposition (serveFileVersion); with download=true a document version answers its Markdown as text/markdown; only a document version read without that parameter carries the JSON above",
		OpaqueContentTypes: []string{"*/*", "text/markdown"},
	},
})

// VersionInput names a version by its document and its number. Number is text, since each number that
// names no version of the document is 404, one that is no number too.
type VersionInput struct {
	routing.PastTime

	ID             string   `path:"id"`
	Number         string   `path:"number"`
	Download       bool     `query:"download"`
	Include        []string `query:"include" enum:"blocks"`
	TaskIdentities bool     `query:"task-identities"`
}

// VersionAnswer is a document's version as JSON, or bytes: a file's, or the Markdown of a download.
// Body writes the one that the version is, with its headers and its status.
type VersionAnswer struct {
	routing.JSONOf[ArtifactVersionText]
	Body func(huma.Context)
}

// ArtifactVersionText is one version of a document: its text, what the list of versions says of it,
// and its blocks where the request asks for them.
type ArtifactVersionText struct {
	Markdown     string                   `json:"markdown"`
	MarkdownTree displaymodel.DisplayTree `json:"markdown_tree,omitempty"`
	model.Version
	Blocks *[]model.ArtifactBlock `json:"blocks,omitempty"`
}
