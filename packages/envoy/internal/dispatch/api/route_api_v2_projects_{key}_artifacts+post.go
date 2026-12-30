package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/projects/{key}/artifacts", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightPath,
		Description: "Upload a project document or file, which no issue holds; its events are its own. " +
			artifactUploadText + " " + artifactUploadPreconditionText + " " + artifactUploadAnswerText + " " +
			"To create a document only if its name is free, set precondition.document to \"absent\". " +
			"A name held by an artifact refuses with 409 ARTIFACT_NAME_TAKEN. " +
			artifactUploadRefusals("") + " 404 PROJECT_NOT_FOUND for a project that does not exist.",
		Handler:  s.uploadProjectArtifactV2,
		Resource: "artifacts", Kind: kindCollection, Key: "{id}",
		Body: requestBody{Kind: bodyUpload, Type: jsonArtifactUpload{}},
		Shape: routeShape{
			Status: http.StatusCreated, Response: artifactUploadV2{}, Advice: documentWriteAdvice{},
			Refusals: uploadPreconditionRefusalAnswers(),
		},
		Scope: scopeProject, ProjectOf: projectPathProject,
		WritesContent: true,
		Replay:        replayKeptOrRecovered(s, s.replayUpload(s.replayedUploadV2)),
		Refusals: documentContentRefusals(uploadBodyRefusals(projectMissingRefusal, documentPreconditionRefusal, documentDeletedRefusal,
			earlierPageRefusedRefusal, deletedSinceReadRefusal, apicode.Refusal{Condition: apicode.ArtifactNameHeld, Code: apicode.ArtifactNameTaken})...),
	}
})
