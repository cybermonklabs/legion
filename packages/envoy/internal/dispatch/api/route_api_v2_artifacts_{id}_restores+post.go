package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/goingapi"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var routePostArtifactsIdRestores = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/artifacts/{id}/restores", Caller: callerRule{Kind: callerSignedIn},
		Going: goingapi.Declared{LeftOut: "a restore a person may make is never one the bar reaches: it always refuses"},
		Sight: sightPath,
		Description: "Restore a deleted document {actor?}. This Dispatch does not restore documents yet: every restore is " +
			"409 RESTORE_NOT_AVAILABLE, a live document's included, and changes no mark, ask, version or event. A " +
			"file, an image and a file of an agent's conversation are 400 ARTIFACT_KIND_MISMATCH; a read-only token " +
			"403 READ_ONLY_TOKEN; a token that does not cover a private project 403 PROJECT_SCOPE; 404 " +
			"ARTIFACT_NOT_FOUND.",
		Handler:  s.restoreArtifact,
		Resource: "restores", Kind: kindCollection,
		Body:  requestBody{Kind: bodyJSON, Type: actorInput{}, Optional: true},
		Shape: routeShape{Status: http.StatusOK, Response: model.Artifact{}, Also: []routeAnswer{{Status: http.StatusConflict}}},
		Scope: scopeProject, ProjectOf: projectPathArtifact,
		IDs: v2DocumentIDs(),
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, documentMissingRefusal, deletedKindRefusal,
			{Condition: apicode.RestoreWithheld, Code: apicode.RestoreNotAvailable},
		},
	}
})
