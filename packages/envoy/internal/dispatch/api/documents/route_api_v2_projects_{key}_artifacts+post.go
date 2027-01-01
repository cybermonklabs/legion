package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/projects/{key}/artifacts", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Description: "Upload a project document or file, which no issue holds; its events are its own. " +
			core.ArtifactUploadText + " " + core.ArtifactUploadPreconditionText + " " + core.ArtifactUploadAnswerText + " " +
			core.ArtifactUploadRefusals("") + " " + core.DocumentLiveRefusalText + " 404 PROJECT_NOT_FOUND for a project that does " +
			"not exist.",
		Handler:  (&Server{Server: s}).uploadProjectArtifactV2,
		Resource: "artifacts", Kind: routing.KindCollection, Key: "{id}",
		Body: routing.RequestBody{Kind: routing.BodyUpload, Type: core.JsonArtifactUpload{}},
		Shape: core.RouteShape{
			Status: http.StatusCreated, Response: core.ArtifactUploadV2{}, Advice: core.DocumentWriteAdvice{},
			Refusals: core.UploadPreconditionRefusalAnswers(),
		},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathProject,
		WritesContent: true,
		Replay:        core.ReplayKeptOrRecovered(s, s.ReplayUpload(s.ReplayedUploadV2)),
		Refusals: core.DocumentUploadRefusals(core.ProjectMissingRefusal, core.DocumentPreconditionRefusal,
			core.DocumentDeletedRefusal, core.EarlierPageRefusedRefusal, core.DeletedSinceReadRefusal, core.DeleteCountNotReadRefusal, core.AnsweredAskKeptRefusal, core.OwnerBusyRefusal),
		RefusalForm: routing.RefusalProblem,
	}
})
