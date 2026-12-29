package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var routePostIssuesKeyArtifacts = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerFiltersIssueKeys, store.OwnerJudgesSpecForm, store.OwnerWalksIssueTree, store.OwnerWritesTextReferences, store.OwnerMaintainsDocumentAnchors, store.OwnerMaintainsDocumentWork, store.OwnerStatesDerivedGraph},
		Method:     http.MethodPost, Pattern: "/issues/{key}/artifacts", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightPath,
		Description: "Upload an issue document or file. " + artifactUploadText + " " + artifactUploadPreconditionText +
			" " + artifactUploadRoleText + " " + artifactUploadAnswerText + " " + artifactUploadRefusals("") +
			" The write's advice rides the answer. 409 ISSUE_CLOSED for a closed issue and 404 ISSUE_NOT_FOUND for one " +
			"that does not exist, both decided before the body is stored to disk or parsed; the body is still read and " +
			"discarded before the answer, and a body past the upload's bound is answered 413 REQUEST_TOO_LARGE instead.",
		Handler:  s.uploadIssueArtifactV2,
		Resource: "artifacts", Kind: kindCollection, Key: "{id}",
		Body: requestBody{Kind: bodyUpload, Type: jsonArtifactUpload{}},
		Shape: routeShape{
			Status: http.StatusCreated, Response: artifactUploadV2{}, Advice: writeAdvice{},
			OtherAdvice: []any{documentWriteAdvice{}}, Refusals: uploadPreconditionRefusalAnswers(),
		},
		Scope: scopeProject, ProjectOf: projectPathIssue,
		WritesContent:      true,
		Replay:             replayKeptOrRecovered(s, s.replayUpload(s.replayedUploadV2)),
		RefusesClosedOwner: true,
		Refusals: documentContentRefusals(
			uploadBodyRefusals(issueMissingRefusal, documentPreconditionRefusal, roleDocumentNameRefusal, documentDeletedRefusal,
				earlierPageRefusedRefusal, deletedSinceReadRefusal)...,
		),
	}
})
