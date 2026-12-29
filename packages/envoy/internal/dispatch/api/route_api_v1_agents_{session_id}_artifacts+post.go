package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var routePostV1AgentsSessionIdArtifacts = declareRoute(routeDecl{
	OwnerRules: []store.OwnerRule{store.OwnerFiltersIssueKeys, store.OwnerJudgesSpecForm, store.OwnerWalksIssueTree, store.OwnerWritesTextReferences, store.OwnerAllocatesArtifactAddress, store.OwnerFindsOutsidersFiles, store.OwnerNumbersArtifactVersion, store.OwnerStatesDerivedGraph},
	Method:     http.MethodPost,
	Pattern:    "/api/v1/agents/{session_id}/artifacts",
	Caller:     callerRule{Kind: callerOwnSession},
	Sight:      sightFiltered,
	Description: "Upload a file or image to an agent's conversation (multipart, as an issue upload, its kind read from " +
		"its bytes): ref_key agent/<session_id>/<slug>, addressed " +
		"dispatch://agent/<session_id>/artifact/<slug>. It holds files and images only: a markdown document " +
		"(JSON content or a text/markdown file) is 400 ARTIFACT_INPUT, since a document belongs to an issue " +
		"or a project. No event is appended. A caller whose credential proves a session of its own uploads " +
		"only into that session: any other session_id is 403 SESSION_SCOPE. Send multipart form fields file " +
		"and name. The summary and actor fields are optional. The upload uses the same bounds, errors and " +
		"file storage as an issue upload. Dispatch recognizes the PNG, JPEG, GIF and WebP media types by " +
		"their bytes and stores them as images using the detected type. It stores other files under their " +
		"declared type, or its normal fallback if none is declared. The artifact has session_id, a null " +
		"issue_key, and an empty project field. Its ref_key is agent/<session_id>/<slug> and its address is " +
		"dispatch://agent/<session_id>/artifact/<slug>. The upload appends no event. Events belong to issues, " +
		"documents or projects, not agent conversations. A credential that proves a session can upload only " +
		"to the conversation of that session. Only a broker-issued access token proves a session. A different " +
		"session_id returns 403 SESSION_SCOPE, which names the target session and points at GET /api/v1/whoami " +
		"for the credential's session. " +
		"A person's cookie proves no session and can upload a file under that person's writing credential. " +
		"Agent conversation artifacts have no document comments, asks, events or subscribers. Their document " +
		"item routes under /api/v1/artifacts/{id}/ return 400 ARTIFACT_AGENT_OWNED. A session_id that is empty " +
		"or holds /, ?, #, whitespace, a control character or a character that ends a reference in text " +
		"(<>\"'`[]|) is 400 INVALID_SESSION_ID. A limited member who names a session that they may not see gets " +
		"404 NOT_FOUND, as for one that does not exist, before the file is read. Each version belongs to its own writer, and the current file " +
		"belongs to its latest version's writer. An upload under a hidden file's name creates the caller's " +
		"own file at the next free slug and returns none of the hidden file's versions.",
	Handler:    (*server).uploadAgentArtifact,
	Replay:     uploadReplayV1,
	BodyLimit:  uploadBodyLimit,
	Successor:  successorIs(http.MethodPost, "/agents/{session_id}/artifacts"),
	WriteClass: scopeSession,
	Shape: routeShape{
		Status: http.StatusCreated, Response: artifactUploadResponse{},
		Request: jsonAgentArtifactUpload{}, Multipart: true,
	},
})
