package documents

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var RoutePostV1ProjectsKeyArtifacts = core.DeclareRoute(core.RouteDecl{
	Method:     http.MethodPost,
	Pattern:    "/api/v1/projects/{key}/artifacts",
	Caller:     routing.Caller{Kind: routing.CallerSignedIn},
	Sight:      routing.SightPath,
	OwnerRules: []store.OwnerRule{store.OwnerWalksIssueTree},
	Description: "Upload a project document or file (JSON or multipart); a file's kind is read from its bytes, and a new artifact's name held to its bound, as an issue upload's are. A new version that is not a person's own and leaves out or retypes the block of an answered ask is 409 ANSWERED_ASK_KEPT, as POST /api/v1/artifacts/{id}/edits answers it, and writes no version. An upload under the name or slug of a retired document, which takes no new text, is 409 DOCUMENT_RETIRED and writes nothing." +
		"\n\n" +
		"An upload creates or versions an artifact owned by the project, with no issue. Dispatch determines " +
		fmt.Sprintf("the kind as for an issue upload. A new artifact's name has at most %d bytes, and its reference "+
			"key <owner>/<slug> at most %d.\n\n", core.MaxNewArtifactNameBytes, documentkit.MaxNewArtifactKeyBytes) +
		artifactUploadVersionDescription +
		"An ask block must have one or more paragraphs followed by at most one final bullet list. A new " +
		"version checks the asks it creates or changes. An invalid ask block gives 400 INVALID_ASK_BLOCK. A " +
		"check block that breaks a ci_check or ci_repo rule gives 400 INVALID_CI_CHECK.\n\n" +
		ArtifactUploadLimitsDescription +
		"If a process holds an open room, Dispatch gives 413 CAP_EXCEEDED with the cause and next step. " +
		"Close the document in all browsers and wait two minutes. An unanswered or refused room question " +
		"returns 409 DOCUMENT_LIVE and writes nothing. Wait two minutes before uploading again. Another " +
		"live build gives 413 CAP_EXCEEDED: wait for deployment to finish. Another rebuild gives 413 " +
		"CAP_EXCEEDED: read the document again before uploading. A room that starts loading after its " +
		"process answered is not covered. Edits a room accepts before its replacement closes do not reach storage.\n\n" +
		"If the configured bucket rejects the file, Dispatch gives 502 FILE_STORE_UNAVAILABLE and writes no " +
		"version.",
	Recovery: func(s *core.Server) core.RecoveryRoute {
		return core.RecoverableWrite[core.UploadRecovery]{Write: (&Server{Server: s}).uploadProjectArtifact, Replay: Of(s).ReplayUpload(Of(s).ReplayedUploadV1), KeepsAnswer: true}.On(s)
	},
	BodyLimit:     core.UploadBodyLimit,
	Successor:     core.SuccessorIs(http.MethodPost, "/projects/{key}/artifacts"),
	WriteClass:    routing.ScopeProject,
	WritesContent: true,
	Shape: core.RouteShape{
		Status: http.StatusCreated, Response: ArtifactUploadResponse{},
		Request: documentkit.JsonArtifactUpload{}, Multipart: true,
		Advice: DocumentWriteAdvice{},
	},
})
