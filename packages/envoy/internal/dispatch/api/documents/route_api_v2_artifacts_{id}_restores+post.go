package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var RoutePostArtifactsIdRestores = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Going: goingapi.Declared{LeftOut: "a restore a person may make is never one the bar reaches: it always refuses"},

		Method: http.MethodPost, Pattern: "/artifacts/{id}/restores", Caller: routing.Caller{Kind: routing.CallerSignedIn},
		Sight: routing.SightPath,
		Description: "Restore a deleted document {actor?}. This Dispatch does not restore documents yet: every restore is " +
			"409 RESTORE_NOT_AVAILABLE, a live document's included, and changes no mark, ask, version or event. A " +
			"file, an image and a file of an agent's conversation are 400 ARTIFACT_KIND_MISMATCH; a read-only token " +
			"403 READ_ONLY_TOKEN; a token that does not cover a private project 403 PROJECT_SCOPE; 404 " +
			"ARTIFACT_NOT_FOUND.",
		Handler:  (&Server{Server: s}).restoreArtifact,
		Resource: "restores", Kind: routing.KindCollection,
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: core.ActorInput{}, Optional: true},
		Shape: core.RouteShape{Status: http.StatusOK, Response: model.Artifact{}, Also: []routing.StatusBody{{Status: http.StatusConflict}}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathArtifact,
		IDs: documentkit.V2DocumentIDs(),
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.DocumentMissingRefusal, deletedKindRefusal,
			{Condition: apicode.RestoreWithheld, Code: apicode.RestoreNotAvailable},
		},
		RefusalForm: routing.RefusalProblem,
	}
})
