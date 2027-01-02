// Package artifacts declares the list of Dispatch's artifacts: the documents, files and images of an
// issue, of a project or of an agent's conversation.
package artifacts

import (
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire"
	wire "github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/absent"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("artifacts", routing.Policy{})

// ByCreation is the order of the list, the oldest artifact first. Neither value of a stored artifact
// ever changes. Its columns name their table, since the list also selects the id as a text, by which
// no index is in order.
var ByCreation = keyset.Order{Name: "created_at", Fixed: true, Columns: []keyset.Column{
	{SQL: "artifacts.created_at", Type: keyset.Time}, {SQL: "artifacts.id", Type: keyset.UUID},
}}

// Place is the place in ByCreation of the artifact id, made at createdAt.
func Place(createdAt time.Time, id uuid.UUID) keyset.Place {
	return keyset.Place{keyset.IntegerValue(createdAt.UnixMicro()), keyset.UUIDValue(id)}
}

// Pages is how the list names its next page.
var Pages = resource.PagedBy(ByCreation)

// List is GET /api/v2/artifacts.
var List = routing.Declare(Operations, routing.Operation[ListInput, ListOutput]{
	Huma: huma.Operation{Method: http.MethodGet, Path: "/artifacts", Description: listText},
	Policy: routing.Policy{
		Caller:        routing.Caller{Kind: routing.CallerSignedIn},
		Sight:         routing.SightOwner,
		OnRequestPool: true,
		Owner: routing.OwnerKeys{In: routing.PartQuery, Keys: []routing.OwnerKey{
			{Name: "issue", Of: routing.ProjectPathIssue, NoneIsFilter: true},
			{Name: "project", Of: routing.ProjectPathProject},
			{Name: "agent", Of: routing.ProjectPathSession, FullMembersOnly: true},
			{Name: "ids", HandlerChecks: true},
			{Name: "source", HandlerChecks: true, Repeats: true},
		}},
		Judge:        &routing.JudgeAdmission{Varies: []string{"issue"}, Queries: []url.Values{{"slug": {"spec"}, "include": {"text"}}}},
		CrossProject: true,
		Versions:     routing.OnlyV2,
		Resource:     "artifacts",
		Kind:         routing.KindCollection,
		Key:          "{id}",
		Read: routing.Read{
			Writes: routing.ReadWritesNothing, AsOf: routing.AsOfAnswers, AtACut: atACut,
			WriteNote: "include= reads the live text or blocks of a document, which the document service may compact as it loads them.",
		},
		AbsentFields: slices.Concat(absent.DocumentFields("/items/*"), absent.BlockFields("/items/*/blocks/*")),
		VariesOnAsks: true,
		List:         resource.Bounds,
		Orders:       Pages.Orders(),
		Refusals: slices.Concat(resource.ListRefusals, Pages.Refusals(), []apicode.Refusal{
			{Condition: apicode.ValuePastBound, Code: apicode.CapExceeded},
			{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound},
			{Condition: apicode.ProjectMissing, Code: apicode.ProjectNotFound},
			{Condition: apicode.AgentArtifactListWithoutPersonScope, Code: apicode.OAuthScopeRequired},
			{Condition: apicode.ActingSessionMismatch, Code: apicode.ActorSessionMismatch},
			{Condition: apicode.FormNotServedAtACut, Code: apicode.AsOfNotServed},
			{Condition: apicode.DocumentServiceDown, Code: apicode.DocServiceUnavailable},
			{Condition: apicode.DocumentHistoryUnloadable, Code: apicode.DocumentUnloadable},
			{Condition: apicode.DocumentNewerContent, Code: apicode.DocNewerContent},
			{Condition: apicode.DocumentOutsideSchema, Code: apicode.DocSchema},
			{Condition: apicode.FileBytesMissing, Code: apicode.FileMissing},
			{Condition: apicode.FileStoreNotConfigured, Code: apicode.FileStoreUnconfigured},
		}),
	},
	Answers: routing.AnswerForm{Refusals: []routing.StatusBody{{Status: http.StatusConflict, Body: wire.OutsideSchemaText{}}}},
})

const listText = "List documents, files and images, the oldest first, of exactly one of issue=, project=, agent=, ids= and source=. " +
	"Each artifact is one row: latest_version is the number of its newest version, latest_version_at and latest_version_size are when " +
	"that version was written and how many bytes it stores, and version_count is how many versions there are. A document has its " +
	"approval too. The versions themselves are GET /api/v2/artifacts/{id}/versions. " +
	"A retired document is listed only where slug= names its exact slug or ids= its id, and its row then has retired: true. " +
	"A deleted document is listed only with include_deleted=true, without its text and its blocks. " +
	"An issue or a project that does not exist, or that the caller may not see, is 404. An agent's conversation that Dispatch holds no file " +
	"of, or that the caller may not read, is an empty list. " +
	"Without slug=, agent= needs the person scope, and no restricted member may send it. " +
	"source= names texts, as <kind>:<id>, and lists the document that each belongs to, once. The answer then has sources: for each source=, " +
	"in the order sent, the id of its document, or null and a code. ARTIFACT_NOT_FOUND is a text that does not exist, that the caller may not " +
	"see, or that belongs to no document that the caller may see, and ARTIFACT_DELETED a text of a deleted document, without include_deleted=true. " +
	"sources covers each source=, also those whose documents are on another page. " +
	"include=questions, with source= alone, gives each document that is not deleted the questions in its text that the caller may see, in the order of the text. " +
	"total counts the whole list on every page."

const atACut = "At a cut the list holds the artifacts that its owner held then, each with its name, its versions and its approval of then. " +
	"include=blocks gives the blocks of the newest version at the cut, and is refused with 500 FILE_MISSING or 503 FILE_STORE_UNCONFIGURED where that " +
	"version stores nothing that can be read. include=text, include=questions, reference= and source= are 400 AS_OF_NOT_SERVED, and so is agent= without slug=. " +
	"A document deleted at the cut is listed only with include_deleted=true. An artifact whose delete kept no row of it is not listed. " +
	"An issue or a project made after the cut is 404."

// IDsMax is the most ids that one request names.
const IDsMax = 256

// SourcesMax is the most texts that one request names.
const SourcesMax = 200

// ListInput is what a request for the list names.
type ListInput struct {
	routing.Chain
	resource.TokenPage
	routing.PastTime

	Issue   routing.Optional[string] `query:"issue" doc:"The key of the issue whose artifacts are listed, its spec among them. Beside project=, none keeps the artifacts that no issue holds."`
	Project routing.Optional[string] `query:"project" doc:"The key of the project whose artifacts are listed, its own and those of its issues."`
	Agent   routing.Optional[string] `query:"agent" doc:"The session id of the agent whose conversation's files and images are listed."`
	IDs     []string                 `query:"ids" doc:"The ids of the artifacts that are listed, at most 256, with a comma and no space between two. It takes whole ids: an id that is shortened or malformed, that no artifact has, or whose artifact the caller may not see, is left out of items and of total."`
	Sources []string                 `query:"source,explode" doc:"A text whose document is listed, as <kind>:<id>: the kind is artifact, ask, comment or message, and the id is a whole id. Send source= again for each further text, at most 200 times."`

	IssueSpecs     routing.Optional[bool]   `query:"issue_specs" doc:"With project= alone: false leaves the specs of its issues out. They are listed where it is not sent."`
	Slug           routing.Optional[string] `query:"slug" doc:"Keeps the artifacts at this slug, and the standing documents of exactly this file name. Not with ids=."`
	Reference      routing.Optional[string] `query:"reference" doc:"With project= alone: keeps the standing artifacts whose id, slug or file name is this text."`
	IncludeDeleted routing.Optional[bool]   `query:"include_deleted" doc:"Lists deleted documents too. Not with agent=."`
	Include        []string                 `query:"include" enum:"text,blocks,questions" doc:"text adds to each document its markdown, its token, its asks and delete_count, and blocks adds its blocks. Both are read live, after the rows, for the ids of this page alone. With either, a page holds at most 20 rows, and 20 where limit is not sent, and a document outside the document schema refuses the whole page with 409 DOC_SCHEMA. questions adds the questions in the text, with source= alone. Not with agent=."`
}

// ListOutput is one page of the list.
type ListOutput struct {
	Body ListedArtifacts
}

// ListedArtifacts is one page of the list, and the document of each text that the request named.
type ListedArtifacts struct {
	dispatchwire.List[ListedArtifact]
	Sources []TextDocument `json:"sources,omitzero" doc:"The document of each source= of the request, in the order sent. It is there with source= alone."`
}

// ListedArtifact is one artifact of the list.
type ListedArtifact struct {
	displaymodel.ArtifactV2
	Questions []TextQuestion `json:"questions,omitzero" doc:"The questions in the text, in the order of the text. It is there with include=questions, on each artifact that is not deleted."`
}

// TextQuestion is a block that asks something, and its ask.
type TextQuestion struct {
	BlockID   string  `json:"question_block_id" doc:"The id of the block in the text."`
	Ask       string  `json:"id" doc:"The id of the ask."`
	Reference *string `json:"ref" doc:"The reference of the ask, and null for an ask that no reference names."`
}

// TextDocument is the document that one text belongs to.
type TextDocument struct {
	Source   string  `json:"source" doc:"The source= as it was sent."`
	Artifact *string `json:"artifact" doc:"The id of its document, and null where the list has none for it."`
	Code     string  `json:"code,omitempty" enum:"ARTIFACT_NOT_FOUND,ARTIFACT_DELETED" doc:"Why artifact is null."`
}
