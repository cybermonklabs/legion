package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerFiltersIssueKeys, store.OwnerJudgesSpecForm, store.OwnerWalksIssueTree, store.OwnerWritesTextReferences, store.OwnerMaintainsDocumentAnchors, store.OwnerMaintainsDocumentWork, store.OwnerStatesDerivedGraph},
		Method:     http.MethodPost, Pattern: "/artifacts/{id}/versions", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightPath,
		Description: "Name a document's current version, a bearer naming its session in actor: a new " +
			"named version of the live document, and artifact.version appended. Answers 201 the version. 400 " +
			"INVALID_VERSION for a blank summary, 400 NOT_DOCUMENT, 409 ISSUE_CLOSED, 404 ARTIFACT_NOT_FOUND.",
		Handler:  s.createNamedVersionV2,
		Resource: "versions", Kind: kindCollection, Key: "{number}",
		Body:  requestBody{Kind: bodyJSON, Type: createVersionInput{}},
		Shape: routeShape{Status: http.StatusCreated, Response: model.Version{}},
		Scope: scopeProject, ProjectOf: projectPathArtifact,
		IDs: v2DocumentIDs(),
		Refusals: documentRefusals(
			undeclaredKeyRefusal, documentMissingRefusal, issueClosedRefusal, documentDeletedRefusal, artifactNotDocumentRefusal, senderProjectHiddenRefusal,
			apicode.Refusal{Condition: apicode.VersionSummaryBlank, Code: apicode.InvalidVersion},
		),
	}
})
