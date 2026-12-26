package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodDelete, Pattern: "/artifacts/{id}", Auth: authAny, Versions: onlyV2,
		Sight: sightPath,
		Description: "Remove a document of an open issue that is still untouched: made by typing a title and never " +
			"written in (the person scope; any other credential is 403 OAUTH_SCOPE_REQUIRED). The removal is permanent: " +
			"it answers 204, appends artifact.removed on the issue, leaves no row of the document behind and marks " +
			"nothing deleted, so the document's name takes a new upload and no restore brings it back. A document that " +
			"holds writing or a later version, an edit that has not settled, or a comment, ask, review, approval " +
			"request, check result, read mark or link from anything in Dispatch is 409 ARTIFACT_NOT_UNTOUCHED, saying " +
			"which of those it is; the issue's spec, a document that plays a role and an artifact that is no document " +
			"read the same refusal; a project's document is 400 ARTIFACT_PROJECT_DOCUMENT; a closed issue's 409 " +
			"ISSUE_CLOSED. A document a database holds marked deleted answers 204 and nothing changes. A removal " +
			"stopped at the 5 s bound of one server transaction before its commit, behind another writer, is 503 " +
			"TRANSACTION_TIMEOUT and removed nothing; one whose bound ends while its commit runs is 503 " +
			"TRANSACTION_OUTCOME_UNKNOWN, and a read of the document shows whether it went. Sending either again is " +
			"safe. 404 ARTIFACT_NOT_FOUND. " +
			"If a lens subtree changes while its transaction plan takes the graph heads, the " +
			"server rolls back the whole attempt and replans in a fresh transaction, up to three total attempts. Only " +
			"if the subtree changes in every attempt is the removal 409 STATE_CONTENDED with Retry-After: 1 and " +
			"nothing written; read again and retry under a new Idempotency-Key.",
		Handler:  s.removeArtifact,
		Resource: "artifacts", Kind: kindItem, Key: "{id}",
		Body:        requestBody{Kind: bodyJSON, Type: actorInput{}, Optional: true},
		Shape:       routeShape{Status: http.StatusNoContent},
		OAuthScopes: v2PersonScope,
		Scope:       scopeProject, ProjectOf: projectPathArtifact,
		IDs: v2DocumentIDs(),
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, documentMissingRefusal, issueClosedRefusal,
			{Condition: apicode.ArtifactTouched, Code: apicode.ArtifactNotUntouched},
			{Condition: apicode.ProjectDocumentRemoved, Code: apicode.ArtifactProjectDocument},
			transactionPastBoundRefusal, commitPastBoundRefusal,
			{Condition: apicode.StateSubtreeMoved, Code: apicode.StateContended},
		},
	}
})
