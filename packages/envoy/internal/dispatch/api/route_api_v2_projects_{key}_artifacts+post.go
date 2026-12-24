package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/projects/{key}/artifacts", Auth: authAny, Versions: onlyV2,
		Sight: sightPath,
		Description: "Upload a project document or file, which no issue holds; its events are its own. " +
			artifactUploadText + " " + artifactUploadPreconditionText + " " + artifactUploadAnswerText + " " +
			artifactUploadRefusals("") + " 404 PROJECT_NOT_FOUND for a project that does " +
			"not exist.",
		Recovery: bindRecoveryRoute(recoveryHandle[uploadRecovery]{server: s, repeat: replayKeptAnswer}, s.uploadProjectArtifactV2, s.replayUpload(s.replayedUploadV2), nil),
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
