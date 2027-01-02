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
		Method: http.MethodPost, Pattern: "/projects/{key}/artifacts", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Upload a project document or file, which no issue holds; its events are its own. " +
			ArtifactUploadText + " " + ArtifactUploadPreconditionText + " " + ArtifactUploadAnswerText + " " +
			"To create a document only if its name is free, set precondition.document to \"absent\". " +
			"A name held by an artifact refuses with 409 ARTIFACT_NAME_TAKEN. " +
			ArtifactUploadRefusals("") + " " + DocumentLiveRefusalText + " 404 PROJECT_NOT_FOUND for a project that does " +
			"not exist.",
		Recovery: core.RecoverableWrite[core.UploadRecovery]{Write: (&Server{Server: s}).uploadProjectArtifactV2, Replay: Of(s).ReplayUpload(Of(s).ReplayedUploadV2), KeepsAnswer: true}.On(s),
		Resource: "artifacts", Kind: routing.KindCollection, Key: "{id}",
		Body: routing.RequestBody{Kind: routing.BodyUpload, Type: documentkit.JsonArtifactUpload{}},
		Shape: core.RouteShape{
			Status: http.StatusCreated, Response: ArtifactUploadV2{}, Advice: DocumentWriteAdvice{},
			Refusals: documentkit.UploadPreconditionRefusalAnswers(),
		},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathProject,
		WritesContent: true,
		Refusals: DocumentUploadRefusals(core.ProjectMissingRefusal, documentkit.DocumentPreconditionRefusal, documentkit.RevisionMissingRefusal,
			core.DocumentDeletedRefusal, core.EarlierPageRefusedRefusal, core.DeletedSinceReadRefusal, core.DeleteCountNotReadRefusal, core.AnsweredAskKeptRefusal, core.OwnerBusyRefusal,
			apicode.Refusal{Condition: apicode.ArtifactNameHeld, Code: apicode.ArtifactNameTaken}),
		RefusalForm: routing.RefusalProblem,
	}
})
