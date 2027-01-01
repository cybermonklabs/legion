package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var RoutePostArtifactsIdRestores = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/artifacts/{id}/restores", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI},
		Going: goingapi.Declared{LeftOut: "a restore a person may make is never one the bar reaches: it always refuses"},
		Sight: core.SightPathForAPI,
		Description: "Restore a deleted document {actor?}. This Dispatch does not restore documents yet: every restore is " +
			"409 RESTORE_NOT_AVAILABLE, a live document's included, and changes no mark, ask, version or event. A " +
			"file, an image and a file of an agent's conversation are 400 ARTIFACT_KIND_MISMATCH; a read-only token " +
			"403 READ_ONLY_TOKEN; a token that does not cover a private project 403 PROJECT_SCOPE; 404 " +
			"ARTIFACT_NOT_FOUND.",
		Handler:  (&Server{Server: s}).restoreArtifact,
		Resource: "restores", Kind: core.KindCollectionForAPI,
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: core.ActorInput{}, Optional: true},
		Shape: core.RouteShape{Status: http.StatusOK, Response: model.Artifact{}, Also: []core.RouteAnswer{{Status: http.StatusConflict}}},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathArtifactForAPI,
		IDs: documentkit.V2DocumentIDs(),
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.DocumentMissingRefusal, deletedKindRefusal,
			{Condition: apicode.RestoreWithheld, Code: apicode.RestoreNotAvailable},
		},
		RefusalForm: core.RefusalProblem,
	}
})
