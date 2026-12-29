package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var routePostAgentsSessionIdArtifacts = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerFiltersIssueKeys, store.OwnerJudgesSpecForm, store.OwnerWalksIssueTree, store.OwnerWritesTextReferences, store.OwnerAllocatesArtifactAddress, store.OwnerFindsOutsidersFiles, store.OwnerNumbersArtifactVersion, store.OwnerStatesDerivedGraph},
		Method:     http.MethodPost, Pattern: "/agents/{session_id}/artifacts", Caller: callerRule{Kind: callerOwnSession}, Versions: onlyV2,
		Sight: sightFiltered,
		Description: "Upload a file or image to an agent's conversation: ref_key agent/<session_id>/<slug>, addressed " +
			"dispatch://agent/<session_id>/artifact/<slug>. " + artifactUploadText + " A conversation holds files and " +
			"images only. " + fileUploadPreconditionText + " " +
			artifactUploadAnswerText + " " +
			artifactUploadRefusals(", a markdown document, as JSON content or a text/markdown file") +
			" No event is appended. A caller whose credential proves a session of its own uploads only into that " +
			"session: any other session_id is 403 SESSION_SCOPE; a session_id that is no session id is 400 " +
			"INVALID_SESSION_ID. A limited member who names a session that they may not see gets 404 NOT_FOUND, as for " +
			"one that does not exist, before the file is read. Each version belongs to its own writer, and the current file belongs to the " +
			"latest version's writer. A hidden same-name file is not replaced: the upload creates the caller's " +
			"own file at the next free slug and returns none of the hidden file's versions.",
		Handler:  s.uploadAgentArtifactV2,
		Resource: "artifacts", Kind: kindCollection, Key: "{id}",
		Body: requestBody{Kind: bodyUpload, Type: jsonAgentArtifactUpload{}},
		Shape: routeShape{
			Status: http.StatusCreated, Response: artifactUploadV2{},
			Refusals: uploadPreconditionRefusalAnswers(),
		},
		Scope: scopeSession, SessionPath: "session_id",
		Replay: replayKeptOrRecovered(s, s.replayUpload(s.replayedUploadV2)),
		Refusals: uploadBodyRefusals(sessionIDMalformedRefusal, documentPreconditionRefusal,
			apicode.Refusal{Condition: apicode.ConversationOutOfReach, Code: apicode.NotFound}),
	}
})
