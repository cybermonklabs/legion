package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var routePostV1ProjectsKeyArtifacts = core.DeclareRoute(core.RouteDecl{
	OwnerRules: []store.OwnerRule{store.OwnerFiltersIssueKeys, store.OwnerJudgesSpecForm, store.OwnerWalksIssueTree, store.OwnerWritesTextReferences, store.OwnerJudgesChecks, store.OwnerMaintainsDocumentAnchors, store.OwnerMaintainsDocumentWork, store.OwnerStatesDerivedGraph},
	Method:     http.MethodPost,
	Pattern:    "/api/v1/projects/{key}/artifacts",
	Caller:     core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:      core.SightPathForAPI,
	Description: "Upload a project document or file (JSON or multipart); a file's kind is read from its bytes, and a new artifact's name held to its bound, as an issue upload's are. A new version that is not a person's own and leaves out or retypes the block of an answered ask is 409 ANSWERED_ASK_KEPT, as POST /api/v1/artifacts/{id}/edits answers it, and writes no version. An upload under the name or slug of a retired document, which takes no new text, is 409 DOCUMENT_RETIRED and writes nothing." +
		"\n\n" +
		"An upload creates or versions an artifact owned by the project, with no issue. Dispatch determines " +
		fmt.Sprintf("the kind as for an issue upload. A new artifact's name and reference key each have a %d-byte ",
			core.MaxNewArtifactKeyBytes) +
		"bound.\n\n" +
		"An ask block must have one or more paragraphs followed by at most one final bullet list. A new " +
		"version checks the asks it creates or changes. An invalid ask block gives 400 INVALID_ASK_BLOCK. A " +
		"check block that breaks a ci_check or ci_repo rule gives 400 INVALID_CI_CHECK.\n\n" +
		core.ArtifactUploadLimitsDescription +
		"If a process may hold an open room, Dispatch instead gives 413 CAP_EXCEEDED and gives the cause and " +
		"next step. Close the document in all browsers and wait two minutes if a room is open. Wait two " +
		"minutes if a live process did not answer or could not be asked. Wait for deployment to finish if " +
		"another build is live. Read the document again before uploading if another rebuild is in progress. A " +
		"room that starts loading after its process answered is not covered. A stale listener can hide a live " +
		"process from the count. Edits a room accepts before its replacement close do not reach storage.\n\n" +
		"If the configured bucket rejects the file, Dispatch gives 502 FILE_STORE_UNAVAILABLE and writes no " +
		"version.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).uploadProjectArtifact(arg0, arg1)
	},
	Replay:        core.UploadReplayV1,
	BodyLimit:     core.UploadBodyLimit,
	Successor:     core.SuccessorIs(http.MethodPost, "/projects/{key}/artifacts"),
	WriteClass:    core.ScopeProjectForAPI,
	WritesContent: true,
	Shape: core.RouteShape{
		Status: http.StatusCreated, Response: core.ArtifactUploadResponse{},
		Request: core.JsonArtifactUpload{}, Multipart: true,
		Advice: core.DocumentWriteAdvice{},
	},
})
