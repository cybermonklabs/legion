package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodDelete, Pattern: "/artifacts/{id}", Auth: authAny, Versions: onlyV2,
		Description: "Delete a document of an issue or of a project {actor?}, on an open or a closed issue, written in " +
			"or not. A session names itself in actor where its credential proves none; a person's own credential - a " +
			"browser cookie, or a personal token - is that person and names nothing. Dispatch keeps every row of it - " +
			"its versions, comments, asks, reviews, check results and links - and marks it deleted with who deleted it " +
			"and when; it answers 204 and no body, and appends artifact.removed to the issue's history, or to a project " +
			"document's own events. The delete withdraws each open block ask of the document and each open approval " +
			"request of it, each resolved with resolution kind document_deleted, the reason `Withdrawn by the delete of " +
			"<name>.` and one ask.resolved; an answered ask stays answered. On a closed issue each ask of the document " +
			"that the close withdrew becomes document_deleted, with an ask.resolved marked quiet, which notifies no one. " +
			"While the document is deleted the issue's close writes no block state into it, and neither the issue's " +
			"reopen nor its ask repair opens a document_deleted ask. Each other document that shows a copy of an open " +
			"block ask of it owes a settlement, which opens an ask of the copy's own. A second delete of a deleted " +
			"document answers 204 and appends nothing. Every read and write of a deleted document then answers 410 " +
			"ARTIFACT_DELETED, naming who deleted it and when, but its events, comments, asks, reviews, check results " +
			"and references, which answer as for a live document, and an upload under its name or its slug, which the " +
			"document keeps, answers it too. The lists of documents, the issue read and both arms of search leave it " +
			"out; an issue's or a project's list asked include_deleted=true lists it. POST " +
			"/api/v2/artifacts/{id}/restores brings it back, and a restore of a live document answers it and changes " +
			"nothing. The issue's primary document and a document that plays a role are 409 " +
			"ARTIFACT_NOT_DELETABLE, saying which; a file, an image and a file of an agent's conversation 400 " +
			"ARTIFACT_KIND_MISMATCH; a read-only token 403 READ_ONLY_TOKEN; a token that does not cover a private " +
			"project 403 PROJECT_SCOPE; 404 ARTIFACT_NOT_FOUND.",
		Handler:  s.removeArtifactV2,
		Resource: "artifacts", Kind: kindItem, Key: "{id}",
		Body:  requestBody{Kind: bodyJSON, Type: actorInput{}, Optional: true},
		Shape: routeShape{Status: http.StatusNoContent},
		Scope: scopeProject, ProjectOf: projectPathArtifact,
		IDs:     v2DocumentIDs(),
		LoneCRs: loneCRV2CorrectionRule(func(in actorInput) *model.Actor { return in.Actor }),
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, documentMissingRefusal, deletedKindRefusal, notDeletableRefusal, actSessionInputRefusal,
		},
	}
})
