package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/artifacts/{id}/restores", Auth: authAny,
		Description: "Restore a deleted document of an issue or of a project {actor?}, on an open or a closed issue. " +
			"A session names itself in actor where its credential proves none; a person's own credential - a browser " +
			"cookie, or a personal token - is that person and names nothing. While a document is deleted, every read and " +
			"write of it answers 410 ARTIFACT_DELETED, naming who deleted it and when, but its events, comments, asks, " +
			"reviews, check results and references; the restore clears the document's deleted mark, so it reads again " +
			"with every version, comment, ask, review, check result and link it kept. The asks its delete withdrew open " +
			"again on an open issue and for a project document; on a closed issue they become withdrawn, so the " +
			"issue's reopen opens them, and each gets an ask.resolved marked quiet, which notifies no one. The " +
			"settlement the document owed at its delete runs, so an edit typed before the delete that no " +
			"settlement saved is in the document again. It answers 200 with the document and appends artifact.restored " +
			"to the issue's history, or to a project document's own events. A restore of a live document answers 200 " +
			"with the document, changes nothing and appends nothing. A file, an image and a file of an agent's " +
			"conversation are 400 ARTIFACT_KIND_MISMATCH; a read-only token 403 READ_ONLY_TOKEN; a token that does not " +
			"cover a private project 403 PROJECT_SCOPE; 404 ARTIFACT_NOT_FOUND.",
		Handler:  s.restoreArtifact,
		Resource: "restores", Kind: kindCollection,
		Body:  requestBody{Kind: bodyJSON, Type: actorInput{}, Optional: true},
		Shape: routeShape{Status: http.StatusOK, Response: model.Artifact{}},
		Scope: scopeProject, ProjectOf: projectPathArtifact,
		IDs:      v2DocumentIDs(),
		LoneCRs:  loneCRV2CorrectionRule(func(in actorInput) *model.Actor { return in.Actor }),
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, documentMissingRefusal, deletedKindRefusal, actSessionInputRefusal},
	}
})
