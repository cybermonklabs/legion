package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/artifacts", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightPath,
		Description: "Upload an issue document or file. " + artifactUploadText + " " + artifactUploadPreconditionText +
			" " + artifactUploadRoleText + " " + artifactUploadAnswerText + " " + artifactUploadRefusals("") +
			" The write's advice rides the answer. 409 ISSUE_CLOSED for a closed issue and 404 ISSUE_NOT_FOUND for one " +
			"that does not exist, both decided before the body is stored to disk or parsed; the body is still read and " +
			"discarded before the answer, and a body past the upload's bound is answered 413 REQUEST_TOO_LARGE instead.",
		Recovery: recoverableWrite[uploadRecovery]{write: s.uploadIssueArtifactV2, replay: s.replayUpload(s.replayedUploadV2), keepsAnswer: true}.on(s),
		Resource: "artifacts", Kind: kindCollection, Key: "{id}",
		Body: requestBody{Kind: bodyUpload, Type: jsonArtifactUpload{}},
		Shape: routeShape{
			Status: http.StatusCreated, Response: artifactUploadV2{}, Advice: writeAdvice{},
			OtherAdvice: []any{documentWriteAdvice{}}, Refusals: uploadPreconditionRefusalAnswers(),
		},
		Scope: scopeProject, ProjectOf: projectPathIssue,
		WritesContent:      true,
		RefusesClosedOwner: true,
		Refusals: documentContentRefusals(
			uploadBodyRefusals(issueMissingRefusal, documentPreconditionRefusal, roleDocumentNameRefusal, documentDeletedRefusal,
				earlierPageRefusedRefusal, deletedSinceReadRefusal)...,
		),
	}
})
