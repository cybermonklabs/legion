package artifacts

import (
	"net/http"
	"slices"

	"github.com/danielgtaylor/huma/v2"

	wire "github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/absent"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Get is GET /api/v2/artifacts/{id}.
var Get = routing.Declare(Operations, routing.Operation[GetInput, GetOutput]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/artifacts/{id}",
		Description: "Read one artifact, of any owner and any kind. " +
			RowText + " " + IncludeText + " " + retiredText + " " +
			"version=<number> reads one version: selected_version holds what Dispatch recorded of it (its number, whether it is a named one, its summary, authors, time, size, type and hash, " +
			"and a file's token), include=text the Markdown that it stores, with no token, asks and delete_count, which belong to the live document, and include=blocks the blocks of that version, " +
			"with ranges into the Markdown as this build renders it, which include=text,blocks answers. A version that stores a file or an image has neither. A number that names no version of it is 404 VERSION_NOT_FOUND. " +
			"include=task_identities, beside include=blocks and version=, adds block_id to plan_task blocks only: the graph address plus @ and " +
			"the first version of the task's uninterrupted run up to that version. " +
			"404 ARTIFACT_NOT_FOUND.",
	},
	Policy: routing.Policy{
		Caller:       routing.Caller{Kind: routing.CallerSignedIn},
		Versions:     routing.OnlyV2,
		Sight:        routing.SightPath,
		Resource:     "artifacts",
		Kind:         routing.KindItem,
		Key:          "{id}",
		IDs:          &routing.IDRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
		Read:         wirekit.AnswersAtACut(IncludeRead, oneAtACut+" version= reads that version as it stood then, and one made after the cut is 404 VERSION_NOT_FOUND."),
		VariesOnAsks: true,
		AbsentFields: slices.Concat(absent.DocumentFields(""), []absent.Field{
			{Pointer: "/token", Reason: absent.ReasonNoToken},
		}, absent.BlockFields("/blocks/*")),
		Refusals: wirekit.DocumentRefusals(
			wirekit.DocumentMissingRefusal, wirekit.DocumentDeletedRefusal,
			apicode.Refusal{Condition: apicode.VersionMissing, Code: apicode.VersionNotFound},
			wirekit.ValueInvalidRefusal,
			apicode.Refusal{Condition: apicode.FileBytesMissing, Code: apicode.FileMissing},
			apicode.Refusal{Condition: apicode.FileStoreNotConfigured, Code: apicode.FileStoreUnconfigured},
		),
	},
	Answers: routing.AnswerForm{Refusals: []routing.StatusBody{{Status: http.StatusConflict, Body: wire.OutsideSchemaText{}}}},
})

// RowText says what the row of an artifact holds.
const RowText = "Each artifact is one row: its own fields " +
	"(kind doc, image or file), latest_version, the number of its newest " +
	"version, latest_version_at, when that version was written, and latest_version_size, the bytes it stores (each " +
	"null for an artifact with no version, and the size null for a version that records none), version_count, how " +
	"many versions it holds, and a document's approval; " +
	"its versions are GET /api/v2/artifacts/{id}/versions. " +
	"A retired document's row carries retired: true, and any other row has no such member."

// IncludeText says what include= adds to a row.
const IncludeText = "include=text adds to each document its canonical markdown, its whole-document token, " +
	"its version, the newest version whose stored markdown is that markdown, and unsettled, false there; " +
	UnsettledText + " (unsettled is null on a row read without include=text); and asks, one entry per ask block in " +
	"document order, its state and answer read from its ask; and delete_count, how many times the document was " +
	"deleted, which a write of its content sends back. A reader that sends Dispatch-Asks: 1 is served markdown " +
	"with none of an ask block's eight server-owned attributes, which it can upload back unchanged; a request without " +
	"that header is served the form kept for one release, with selected, answer and invalid taken off every ask block " +
	"and state, answered_by, answered_at, copied_from and copied_from_document as the document holds them; both forms " +
	"answer the same token. include=blocks adds its blocks; " +
	"include=text,blocks " +
	"reads all of them from one tree, so another session's write cannot split the blocks' ranges from the markdown " +
	"they index. A file or an image carries neither. A document outside the document schema has no text and no " +
	"blocks: a read that asks for them is 409 DOC_SCHEMA with the delete_count of the first such document."

// UnsettledText says what the member unsettled means.
const UnsettledText = "unsettled is true when the markdown answered equals no stored version's markdown: the " +
	"document holds edits no version holds yet, or its newest version was rendered by an older build; version is " +
	"then the newest version, not the version of this text"

// IncludeRead is the read of a route that takes include=.
var IncludeRead = wirekit.ReadNoHistoryNoted("include=text or blocks reads live document text or blocks. " + wirekit.DocsCompactionNote)

// TypelessVersionAtACut ends a sentence on a read of text or blocks at a past time.
const TypelessVersionAtACut = ", a newest version at the cut that stores no markdown, no bytes and no hash is refused as " +
	"GET /api/v2/artifacts/{id}/versions/{number} refuses it: 500 FILE_MISSING, or 503 FILE_STORE_UNCONFIGURED where no file store is configured. " +
	"A read that asks for neither text nor blocks reads no version's text, and answers 200."

const oneAtACut = "At a cut the route reads the artifact as it stood at the cut: its name, its versions made by then, which latest_version and version_count count, " +
	"and a document's approval at the cut. It carries " + contracts.DispatchDocumentRetiredHeader + " and retired only where the document was retired by then. " +
	"include=text answers the markdown and the token of the document's newest version at the cut, and include=blocks the blocks of that version. " +
	"With include=text or include=blocks" + TypelessVersionAtACut + " " + wirekit.AsOfRemovedDocumentAtACut

const retiredText = "The answer for a retired document also carries " + contracts.DispatchDocumentRetiredHeader + ": " +
	contracts.DispatchDocumentRetiredValue + ". A list of its owner's documents leaves it out unless slug= names its exact slug, " +
	"it takes no new text, and each version it saved stays readable. Any other answer carries no such header."

// GetInput is what a request for one artifact names.
type GetInput struct {
	routing.Chain
	routing.PastTime

	ID      string                `path:"id"`
	Version routing.Optional[int] `query:"version" minimum:"1" maximum:"2147483647"`
	Include []string              `query:"include" enum:"text,blocks,task_identities"`
}

// Includes reports whether the request asks for part.
func (in *GetInput) Includes(part string) bool { return slices.Contains(in.Include, part) }

// GetOutput is one artifact. Retired is set on a retired document alone.
type GetOutput struct {
	Retired string `header:"Dispatch-Document-Retired" hidden:"true"`
	Body    ArtifactReadV2
}

// ArtifactReadV2 is one artifact as GET /api/v2/artifacts/{id} answers it: its row, and the version
// that the request asks for.
type ArtifactReadV2 struct {
	displaymodel.ArtifactV2
	SelectedVersion *model.Version `json:"selected_version,omitempty"`
}
