package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/projects/{key}/artifacts", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Description: "Upload a project document or file, which no issue holds; its events are its own. " +
			ArtifactUploadText + " " + ArtifactUploadPreconditionText + " " + ArtifactUploadAnswerText + " " +
			ArtifactUploadRefusals("") + " " + DocumentLiveRefusalText + " 404 PROJECT_NOT_FOUND for a project that does " +
			"not exist.",
		Going:    goingapi.Declared{Row: "Upload a document to", Words: goingUploadWords, Leaves: goingapi.LeavesMade, Example: "add a runbook document to the WEB project"},
		Handler:  (&Server{Server: s}).uploadProjectArtifactV2,
		Resource: "artifacts", Kind: core.KindCollectionForAPI, Key: "{id}",
		Body: core.RequestBodyForAPI{Kind: core.BodyUploadForAPI, Type: documentkit.JsonArtifactUpload{}},
		Shape: core.RouteShape{
			Status: http.StatusCreated, Response: ArtifactUploadV2{}, Advice: DocumentWriteAdvice{},
			Refusals: documentkit.UploadPreconditionRefusalAnswers(),
		},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathProjectForAPI,
		WritesContent: true,
		Replay:        core.ReplayKeptOrRecovered(s, Of(s).ReplayUpload(Of(s).ReplayedUploadV2)),
		Refusals: DocumentUploadRefusals(core.ProjectMissingRefusal, documentkit.DocumentPreconditionRefusal, documentkit.UploadVersionMissingRefusal,
			core.DocumentDeletedRefusal, core.EarlierPageRefusedRefusal, core.DeletedSinceReadRefusal, core.DeleteCountNotReadRefusal, core.AnsweredAskKeptRefusal, core.OwnerBusyRefusal),
		RefusalForm: core.RefusalProblem,
	}
})
