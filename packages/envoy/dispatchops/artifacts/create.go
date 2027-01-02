package artifacts

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Create is POST /api/v2/artifacts.
var Create = routing.Declare(Operations, routing.Operation[CreateInput, CreateOutput]{
	Huma: huma.Operation{
		Method: http.MethodPost, Path: "/artifacts", DefaultStatus: http.StatusCreated, Description: createText,
	},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn},
		Sight:  routing.SightOwner,
		Scope:  routing.ScopeOwner,
		Owner: routing.OwnerKeys{In: routing.PartQuery, Keys: []routing.OwnerKey{
			{Name: "issue", Of: routing.ProjectPathIssue},
			{Name: "project", Of: routing.ProjectPathProject},
			{Name: "agent", Of: routing.ProjectPathSession, FullMembersOnly: true},
		}},
		Versions:           routing.OnlyV2,
		KeptAnswer:         routing.KeptNoProject,
		RefusesClosedOwner: true,
		Resource:           "artifacts",
		Kind:               routing.KindCollection,
		Key:                "{id}",
		Refusals: []apicode.Refusal{
			{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown},
			{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput},
			{Condition: apicode.ValuePastBound, Code: apicode.CapExceeded},
			{Condition: apicode.FreeNameRefused, Code: apicode.InvalidInput},
			{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound},
			{Condition: apicode.IssueMissing, Code: apicode.NotFound},
			{Condition: apicode.ProjectMissing, Code: apicode.ProjectNotFound},
			{Condition: apicode.ProjectNotCovered, Code: apicode.ProjectScope},
			{Condition: apicode.OwnerIssueClosed, Code: apicode.IssueClosed},
			{Condition: apicode.OwnerBusy, Code: apicode.EditQueueFull},
			{Condition: apicode.UploadInvalid, Code: apicode.InvalidArtifact},
			{Condition: apicode.UploadInputRefused, Code: apicode.ArtifactInput},
			{Condition: apicode.UploadKindMismatch, Code: apicode.ArtifactKindMismatch},
			{Condition: apicode.UploadTextNotUTF8, Code: apicode.InvalidUTF8},
			{Condition: apicode.UploadTextHoldsNUL, Code: apicode.NULCharacter},
			{Condition: apicode.BodyTooLarge, Code: apicode.CapExceededTooLarge},
			{Condition: apicode.FileStoreDown, Code: apicode.FileStoreUnavailable},
			{Condition: apicode.RoleDocumentName, Code: apicode.ArtifactRoleName},
			{Condition: apicode.PreconditionMalformed, Code: apicode.InvalidPrecondition},
			{Condition: apicode.RevisionMoved, Code: apicode.PreconditionFailed},
			{Condition: apicode.RevisionMissing, Code: apicode.PreconditionRequired},
			{Condition: apicode.EarlierPageWrite, Code: apicode.EarlierPageRefused},
			{Condition: apicode.DeletedSinceRead, Code: apicode.DocumentDeletedSinceRead},
			{Condition: apicode.DeleteCountAboveDocument, Code: apicode.DeleteCountNotRead},
			{Condition: apicode.DocumentDeleted, Code: apicode.ArtifactDeleted},
			{Condition: apicode.RetiredDocumentWritten, Code: apicode.DocumentRetired},
			{Condition: apicode.RetiredDecisionsDocumentWritten, Code: apicode.DecisionsAreNodes},
			{Condition: apicode.IssueDocumentNamedDecisions, Code: apicode.DecisionsAreNodes},
			{Condition: apicode.PlanDocumentWriterNotHolder, Code: apicode.RunReportForbidden},
			{Condition: apicode.PlanDocumentGrantStale, Code: apicode.RunReportConflict},
			{Condition: apicode.AnsweredAskBlockDropped, Code: apicode.AnsweredAskKept},
			{Condition: apicode.MarkdownRefused, Code: apicode.InvalidMarkdown},
			{Condition: apicode.DocumentPointerBroken, Code: apicode.InvalidMarkdown},
			{Condition: apicode.ReferencedBlockIndexOwed, Code: apicode.BlockIndexOwed},
			{Condition: apicode.AskBlockRefused, Code: apicode.InvalidAskBlock},
			{Condition: apicode.CICheckRuleBroken, Code: apicode.InvalidCICheck},
			{Condition: apicode.CheckBranchesInvalid, Code: apicode.InvalidCheckBranches},
			{Condition: apicode.DocumentOpenInRoom, Code: apicode.DocumentLive},
			{Condition: apicode.DocumentServiceDown, Code: apicode.DocServiceUnavailable},
			{Condition: apicode.DocumentHistoryUnloadable, Code: apicode.DocumentUnloadable},
			{Condition: apicode.DocumentNewerContent, Code: apicode.DocNewerContent},
			{Condition: apicode.DocumentOutsideSchema, Code: apicode.DocSchema},
		},
	},
	Body: routing.BodyForm{WritesContent: true},
	Answers: routing.AnswerForm{
		Advice: displaymodel.WriteAdvice{}, OtherAdvice: []any{displaymodel.DocumentWriteAdvice{}},
		Refusals: []routing.StatusBody{{Status: http.StatusConflict, Body: displaymodel.EditPreconditionError{}}},
	},
})

const createText = "Upload a document, a file or an image to exactly one owner, which the query names, so that an upload the caller may not make is " +
	"refused before its body is read. JSON stores a Markdown document. multipart/form-data stores its file part: a text/markdown file is a document, a " +
	"PNG, JPEG, GIF or WebP by its bytes is an image, and any other is a file under the type that it declares. An agent's conversation holds files and " +
	"images only. An issue's plan and verification document are always documents. " +
	"The first upload under a name needs no precondition. One under a name or slug that the owner already holds stores the next version of that " +
	"artifact, and names as precondition {document} the token of the version it replaces: for a document the token that GET " +
	"/api/v2/artifacts/{id}?include=text answers, and for a file or an image the one that GET /api/v2/artifacts/{id}/versions?sort=-number&limit=1 " +
	"answers on its version. One that names none is 428 PRECONDITION_REQUIRED and writes nothing: the refusal says which version stands, who wrote it " +
	"and when, and how to read its token. A stale token is 409 PRECONDITION_FAILED with the token and the version that stand. Dispatch checks the token " +
	"under the write lock, so of two uploads that name one token one is stored. A session whose credential proves its id names none over a file or an " +
	"image whose newest version it made itself. Where Dispatch holds no token, nobody names one: over a document outside the document schema, over a " +
	"file version stored without a hash, and over a file that a Markdown upload turns into the issue's plan or verification. " +
	"Answers 201 for a new artifact and for a new version alike. version.token is the token of exactly what the upload stored, for the next upload to " +
	"name. Dispatch can change a document after the upload, and an upload that names the older token is then refused with the one that stands. " +
	"The answer to a request sent again under its Idempotency-Key can leave out a document's token. " +
	"A file past 25 MB and a Markdown document past 1 MiB are 413 REQUEST_TOO_LARGE."

// CreateInput is an upload. File holds the file of a multipart upload, whose fields are the members of Body.
type CreateInput struct {
	routing.Chain

	Issue    routing.Optional[string] `query:"issue" doc:"The key of the issue that gets the upload."`
	Project  routing.Optional[string] `query:"project" doc:"The key of the project that gets the upload, which no issue then holds."`
	Agent    routing.Optional[string] `query:"agent" doc:"The session id of the agent whose conversation gets the file or the image. A session's own credential uploads to its own conversation alone."`
	FreeName bool                     `query:"free_name" doc:"true stores the upload as a new artifact that replaces nothing: where the owner already holds the name, a deleted artifact included, the upload takes the first free one, such as image-2.png for image.png, and the answer names it. It is refused beside a precondition. A name that Dispatch keeps for a document of the issue is refused as it is without free_name."`

	Body CreateArtifactInput
	File routing.UploadFile
}

// CreateArtifactInput is what an upload says of what it stores.
type CreateArtifactInput struct {
	Name         string                  `json:"name" required:"true" doc:"The artifact's name, without the space around it."`
	Content      *string                 `json:"content" doc:"The Markdown of a document. A multipart upload sends a file instead."`
	Summary      string                  `json:"summary" doc:"What this version changed."`
	Actor        *model.Actor            `json:"actor" doc:"The session that writes, for a caller with a bearer token."`
	Precondition *model.EditPrecondition `json:"precondition" doc:"The token of the version that the upload replaces, in document. blocks is refused."`
	DeleteCount  *int64                  `json:"delete_count" minimum:"0" doc:"How many times the document had been deleted when its content was read, which its text read answers. Absent is 0."`
}

// CreateOutput is the stored artifact and version, with the advice of the write.
type CreateOutput struct {
	routing.JSONOf[displaymodel.ArtifactUploadV2]
	Body any
}
