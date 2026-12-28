package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var routePostArtifactsIdRestores = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/artifacts/{id}/restores", Caller: callerRule{Kind: callerSignedIn},
		Sight: sightPath,
		Description: "Restore a deleted document of a project or of an open or closed issue {actor?}. " +
			artifactMarkActorDescription + "\n\n" +
			"When marked deletion is enabled for the project, restore clears the deleted mark without resetting delete_count. " +
			"It keeps the stored document, versions, comments, asks, reviews, check results and links. " +
			"Restore reopens the asks that delete withdrew, except on a closed issue, where the asks remain withdrawn until the issue reopens. " +
			"It schedules settlement of stored edits and appends artifact.restored to the issue's history or the project document's events. " +
			"It answers 200 with the document. Restoring a live document also answers 200 with the document but changes nothing and appends no event.\n\n" +
			"When marked deletion is disabled for the project, restore answers 409 RESTORE_NOT_AVAILABLE even for a live document. " +
			"It changes no mark, ask, version or event. " +
			"A file, image or agent conversation attachment answers 400 ARTIFACT_KIND_MISMATCH. " +
			"A read-only token gets 403 READ_ONLY_TOKEN. A token that does not cover the project gets 403 PROJECT_SCOPE. " +
			"An artifact the caller cannot see or that does not exist answers 404 ARTIFACT_NOT_FOUND.\n\n" +
			artifactWriteBoundDescription,
		Handler:  s.restoreArtifact,
		Resource: "restores", Kind: kindCollection,
		Body:  requestBody{Kind: bodyJSON, Type: actorInput{}, Optional: true},
		Shape: routeShape{Status: http.StatusOK, Response: model.Artifact{}, Also: []routeAnswer{{Status: http.StatusConflict}}},
		Scope: scopeProject, ProjectOf: projectPathArtifact,
		IDs: v2DocumentIDs(),
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, documentMissingRefusal, deletedKindRefusal,
			{Condition: apicode.RestoreWithheld, Code: apicode.RestoreNotAvailable},
			transactionPastBoundRefusal, commitPastBoundRefusal,
		},
	}
})
