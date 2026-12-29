package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/projects/{key}/artifacts", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightPath,
		Description: "Upload a project document or file, which no issue holds; its events are its own. " +
			artifactUploadText + " " + artifactUploadPreconditionText + " " + artifactUploadAnswerText + " " +
			artifactUploadRefusals("") + " 404 PROJECT_NOT_FOUND for a project that does " +
			"not exist.",
		Recovery: recoverableWrite[uploadRecovery]{write: s.uploadProjectArtifactV2, replay: s.replayUpload(s.replayedUploadV2), keepsAnswer: true}.on(s),
		Resource: "artifacts", Kind: kindCollection, Key: "{id}",
		Body: requestBody{Kind: bodyUpload, Type: jsonArtifactUpload{}},
		Shape: routeShape{
			Status: http.StatusCreated, Response: artifactUploadV2{}, Advice: documentWriteAdvice{},
			Refusals: uploadPreconditionRefusalAnswers(),
		},
		Scope: scopeProject, ProjectOf: projectPathProject,
		WritesContent: true,
		Refusals: documentContentRefusals(uploadBodyRefusals(projectMissingRefusal, documentPreconditionRefusal, documentDeletedRefusal,
			earlierPageRefusedRefusal, deletedSinceReadRefusal)...),
	}
})
