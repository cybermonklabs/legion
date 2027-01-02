package documents

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"net/http"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/artifacts", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Upload an issue document or file. " + ArtifactUploadText + " " + ArtifactUploadPreconditionText +
			" " + artifactUploadRoleText + " " + ArtifactUploadAnswerText + " " + ArtifactUploadRefusals("") + " " + DocumentLiveRefusalText +
			" The write's advice rides the answer. 409 ISSUE_CLOSED for a closed issue and 404 ISSUE_NOT_FOUND for one " +
			"that does not exist, both decided before the body is stored to disk or parsed; the body is still read and " +
			"discarded before the answer, and a body past the upload's bound is answered 413 REQUEST_TOO_LARGE instead. " +
			"An issue that does not exist when the upload reads it after the body, before the upload takes the issue's " +
			"owner lock, is answered 404 NOT_FOUND.",
		Going:    goingapi.Declared{Row: "Upload a document to", Words: goingUploadWords, Leaves: goingapi.LeavesMade, Example: "attach a design doc to this issue with the API outline"},
		Recovery: core.RecoverableWrite[core.UploadRecovery]{Write: (&Server{Server: s}).uploadIssueArtifactV2, Replay: Of(s).ReplayUpload(Of(s).ReplayedUploadV2), KeepsAnswer: true}.On(s),
		Resource: "artifacts", Kind: routing.KindCollection, Key: "{id}",
		Body: routing.RequestBody{Kind: routing.BodyUpload, Type: documentkit.JsonArtifactUpload{}},
		Shape: core.RouteShape{
			Status: http.StatusCreated, Response: ArtifactUploadV2{}, Advice: displaymodel.WriteAdvice{},
			OtherAdvice: []any{DocumentWriteAdvice{}}, Refusals: documentkit.UploadPreconditionRefusalAnswers(),
		},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		WritesContent:      true,
		RefusesClosedOwner: true,
		Refusals: DocumentUploadRefusals(core.PlanDocumentWriteRefusals(documentkit.IssueMissingRefusal, documentkit.DocumentPreconditionRefusal, documentkit.RevisionMissingRefusal, roleDocumentNameRefusal,
			core.DocumentDeletedRefusal, core.EarlierPageRefusedRefusal, core.DeletedSinceReadRefusal, core.DeleteCountNotReadRefusal, core.AnsweredAskKeptRefusal, core.OwnerBusyRefusal,
			apicode.Refusal{Condition: apicode.IssueDocumentNamedDecisions, Code: apicode.DecisionsAreNodes}, core.RetiredDecisionsWrittenRefusal,
			apicode.Refusal{Condition: apicode.IssueMissing, Code: apicode.NotFound}, core.IssueClosedRefusal,
			core.PointerIndexOwedRefusal)...),
		RefusalForm: routing.RefusalProblem,
	}
})
