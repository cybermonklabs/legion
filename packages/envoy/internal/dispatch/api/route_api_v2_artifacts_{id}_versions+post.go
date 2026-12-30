package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		OwnerRules: []store.OwnerRule{store.OwnerFiltersIssueKeys, store.OwnerJudgesSpecForm, store.OwnerWalksIssueTree, store.OwnerWritesTextReferences, store.OwnerJudgesChecks, store.OwnerMaintainsDocumentAnchors, store.OwnerMaintainsDocumentWork, store.OwnerStatesDerivedGraph},
		Method:     http.MethodPost, Pattern: "/artifacts/{id}/versions", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Description: "Name a document's current version, a bearer naming its session in actor: a new " +
			"named version of the live document, and artifact.version appended. Answers 201 the version. 400 " +
			"INVALID_VERSION for a blank summary, 400 NOT_DOCUMENT, 409 ISSUE_CLOSED, 404 ARTIFACT_NOT_FOUND.",
		Handler:  (&server{Server: s}).createNamedVersionV2,
		Resource: "versions", Kind: core.KindCollectionForAPI, Key: "{number}",
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: core.CreateVersionInput{}},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: model.Version{}},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathArtifactForAPI,
		IDs: v2DocumentIDs(),
		Refusals: core.DocumentRefusals(
			core.UndeclaredKeyRefusal, core.DocumentMissingRefusal, core.IssueClosedRefusal, core.DocumentDeletedRefusal, core.ArtifactNotDocumentRefusal,
			apicode.Refusal{Condition: apicode.VersionSummaryBlank, Code: apicode.InvalidVersion},
		),
	}
})
