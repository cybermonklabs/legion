package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/agents/{session_id}/artifacts", Auth: authAny, Versions: onlyV2,
		Description: "Upload a file or image to an agent's conversation: ref_key agent/<session_id>/<slug>, addressed " +
			"dispatch://agent/<session_id>/artifact/<slug>. " + artifactUploadText + " A conversation holds files and " +
			"images only. " + fileUploadPreconditionText + " " +
			artifactUploadAnswerText + " " +
			artifactUploadRefusals(", a markdown document, as JSON content or a text/markdown file") +
			" Send multipart fields file and name, with optional summary, actor and precondition. The upload uses " +
			"the same bounds, errors and file storage as an issue upload. Other files use their declared " +
			"type, or the normal fallback when none is declared. The artifact has session_id, null issue_key and " +
			"an empty project. It has no document comments, asks, events or subscribers. Document-only item routes " +
			"under /api/v2/artifacts/{id}/ return 400 ARTIFACT_AGENT_OWNED. No event is appended because events " +
			"belong to issues, documents or projects, not agent conversations. Only a broker-issued access token " +
			"proves a session. Such a credential uploads only to its own session_id, otherwise 403 SESSION_SCOPE " +
			"names the credential's session and the target. A person's cookie proves no session and can upload " +
			"to the conversation in the path. An empty session_id or one containing /, ?, #, whitespace, a control " +
			"character or <>\"'`[]| is 400 INVALID_SESSION_ID on every agent artifact route.",
		Handler:  s.uploadAgentArtifactV2,
		Resource: "artifacts", Kind: kindCollection, Key: "{id}",
		Body: requestBody{Kind: bodyUpload, Type: jsonArtifactUpload{}},
		Shape: routeShape{
			Status: http.StatusCreated, Response: artifactUploadV2{},
			Refusals: uploadPreconditionRefusalAnswers(),
		},
		Scope: scopeSession, SessionPath: "session_id",
		Replay:   replayKeptOrRecovered(s, s.replayUpload(s.replayedUploadV2)),
		Refusals: uploadBodyRefusals(sessionIDMalformedRefusal, documentPreconditionRefusal),
	}
})
