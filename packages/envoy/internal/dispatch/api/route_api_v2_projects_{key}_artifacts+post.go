package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		OwnerRules: []store.OwnerRule{store.OwnerFiltersIssueKeys, store.OwnerJudgesSpecForm, store.OwnerWalksIssueTree, store.OwnerWritesTextReferences, store.OwnerJudgesChecks, store.OwnerMaintainsDocumentAnchors, store.OwnerMaintainsDocumentWork, store.OwnerStatesDerivedGraph},
		Method:     http.MethodPost, Pattern: "/projects/{key}/artifacts", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Description: "Upload a project document or file, which no issue holds; its events are its own. " +
			core.ArtifactUploadText + " " + core.ArtifactUploadPreconditionText + " " + core.ArtifactUploadAnswerText + " " +
			core.ArtifactUploadRefusals("") + " 404 PROJECT_NOT_FOUND for a project that does " +
			"not exist.",
		Handler:  (&server{Server: s}).uploadProjectArtifactV2,
		Resource: "artifacts", Kind: core.KindCollectionForAPI, Key: "{id}",
		Body: core.RequestBodyForAPI{Kind: core.BodyUploadForAPI, Type: core.JsonArtifactUpload{}},
		Shape: core.RouteShape{
			Status: http.StatusCreated, Response: core.ArtifactUploadV2{}, Advice: core.DocumentWriteAdvice{},
			Refusals: core.UploadPreconditionRefusalAnswers(),
		},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathProjectForAPI,
		WritesContent: true,
		Replay:        core.ReplayKeptOrRecovered(s, s.ReplayUpload(s.ReplayedUploadV2)),
		Refusals: core.DocumentContentRefusals(core.UploadBodyRefusals(core.ProjectMissingRefusal, core.DocumentPreconditionRefusal, core.DocumentDeletedRefusal,
			core.EarlierPageRefusedRefusal, core.DeletedSinceReadRefusal)...),
	}
})
