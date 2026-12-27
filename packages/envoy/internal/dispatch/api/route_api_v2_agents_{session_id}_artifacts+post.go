package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerAllocatesArtifactAddress, store.OwnerFiltersIssueKeys, store.OwnerJudgesSpecForm, store.OwnerStatesDerivedGraph, store.OwnerWalksIssueTree, store.OwnerWritesTextReferences},
		Method:     http.MethodPost, Pattern: "/agents/{session_id}/artifacts", Auth: authAny, Versions: onlyV2,
		Sight: sightPath,
		Description: "Upload a file or image to an agent's conversation: ref_key agent/<session_id>/<slug>, addressed " +
			"dispatch://agent/<session_id>/artifact/<slug>. " + artifactUploadText + " A conversation holds files and " +
			"images only. " + fileUploadPreconditionText + " " +
			artifactUploadAnswerText + " " +
			artifactUploadRefusals(", a markdown document, as JSON content or a text/markdown file") +
			" No event is appended. A caller whose credential proves a session of its own uploads only into that " +
			"session: any other session_id is 403 SESSION_SCOPE; a session_id that is no session id is 400 " +
			"INVALID_SESSION_ID, for a caller that sees every row, and a caller that does not gets the 404 of a " +
			"conversation it may not read first, whatever the session_id's shape. A hidden same-name file is not " +
			"replaced: the upload creates the caller's own file at the next free slug and returns none of the " +
			"hidden file's versions.",
		Handler:  s.uploadAgentArtifactV2,
		Resource: "artifacts", Kind: kindCollection, Key: "{id}",
		Body: requestBody{Kind: bodyUpload, Type: jsonAgentArtifactUpload{}},
		Shape: routeShape{
			Status: http.StatusCreated, Response: artifactUploadV2{},
			Refusals: uploadPreconditionRefusalAnswers(),
		},
		Scope: scopeSession, SessionPath: "session_id",
		Replay:   replayKeptOrRecovered(s, s.replayUpload(s.replayedUploadV2)),
		Refusals: uploadBodyRefusals(sessionIDMalformedRefusal, documentPreconditionRefusal),
	}
})
