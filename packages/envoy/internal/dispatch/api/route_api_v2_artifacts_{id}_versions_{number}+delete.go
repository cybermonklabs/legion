package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodDelete, Pattern: "/artifacts/{id}/versions/{number}", Auth: authAny,
		Description: "Delete one version of a file or an image of an issue or of a project {actor?}, on an open or a " +
			"closed issue, while a later version of it is live. A session names itself in actor where its credential " +
			"proves none; a person's own credential - a browser cookie, or a personal token - is that person and names " +
			"nothing. The version keeps its row, its number, its size and its type, with who deleted it and when, and " +
			"holds no bytes and no hash; the object of its hash is removed from the file store once no live version " +
			"holds it, and the other versions do not change. It answers 204 and no body, and appends artifact.removed " +
			"{artifact, version}, the file and the number of the version, to the issue's history, or to a project " +
			"file's own events. It cannot be undone. A second delete of a deleted version answers 204 and appends " +
			"nothing. The latest live version is 409 ARTIFACT_VERSION_LATEST: upload a new version first, or delete " +
			"the whole file. A document's version, live or deleted, is 409 " +
			"ARTIFACT_VERSION_DOCUMENT: a document's versions are its history; a file of an agent's conversation 400 " +
			"ARTIFACT_AGENT_OWNED; a {number} that is no whole number from 1 to 2147483647 400 INVALID_VERSION; a " +
			"number the file has no version of 404 VERSION_NOT_FOUND; a read-only token 403 READ_ONLY_TOKEN; a token " +
			"that does not cover a private project 403 PROJECT_SCOPE; 404 ARTIFACT_NOT_FOUND. " +
			specWriterDocumentText("the delete of a version of a file stored under the slug of its Verification document, as an upload of a file under the name verification.md once stored one,"),
		Handler:  s.removeArtifactVersion,
		Resource: "versions", Kind: kindItem, Key: "{number}",
		Body:  requestBody{Kind: bodyJSON, Type: actorInput{}, Optional: true},
		Shape: routeShape{Status: http.StatusNoContent},
		Scope: scopeProject, ProjectOf: projectPathArtifact,
		IDs: v2DocumentIDs(),
		Refusals: []apicode.Refusal{
			undeclaredKeyRefusal, documentMissingRefusal, documentOfConversationRefusal, versionOfDocumentRefusal,
			specWriterNotArchitectRefusal, versionNumberMalformedRefusal, versionMissingRefusal, versionLatestLiveRefusal,
		},
	}
})
