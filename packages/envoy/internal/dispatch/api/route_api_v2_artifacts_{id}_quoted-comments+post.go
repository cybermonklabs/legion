package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/artifacts/{id}/quoted-comments", Auth: authAny, Versions: onlyV2,
		Description: "Comment on a quote of a project document, placed by the text it was read from: the comment " +
			"POST /api/v2/artifacts/{id}/comments writes, its anchor replaced by quoted, which starts a thread, so " +
			"reply_to, reply_to_block and ask_id are 400 INVALID_COMMENT; quoted.artifact names this document by its id " +
			"or its slug, and any other is 400 INVALID_ANCHOR. " + quotedAnchorDescription +
			" A quoted comment on a retired document, which takes no new text, is 409 DOCUMENT_RETIRED and writes nothing." +
			" A deleted document is 410 ARTIFACT_DELETED, naming who deleted it and when; the refusal is not cached." +
			" Answers 201 the comment with ask_waiting_on beside it, as the comments route does; a repeat under its " +
			"Idempotency-Key answers the comment as it stands, its owed mentions sent again. 400 ARTIFACT_LINKED for an " +
			"issue's document, 400 ARTIFACT_AGENT_OWNED for a conversation's file, 404 ARTIFACT_NOT_FOUND.",
		Handler:  s.createArtifactQuotedCommentV2,
		Resource: "quoted-comments", Kind: kindCollection, Key: "{id}",
		Body:  requestBody{Kind: bodyJSON, Type: quotedCommentInput{}},
		Shape: routeShape{Status: http.StatusCreated, Response: commentWriteResponse{}, Advice: writeAdvice{}},
		Scope: scopeProject, ProjectOf: projectPathArtifact,
		IDs:      v2DocumentIDs(),
		Replay:   replayRecovered(s, s.replayComment),
		Refusals: quotedCommentRefusals(projectDocumentRefusals()...),
	}
})
