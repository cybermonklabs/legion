package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/projects/{key}/artifacts",
	Auth:    authAny,
	Description: "Upload a project document or file (JSON or multipart); a file's kind is read from its bytes, and a new artifact's name held to its bound, as an issue upload's are." +
		"\n\n" +
		"An upload creates or versions an artifact owned by the project, with no issue. Dispatch determines " +
		fmt.Sprintf("the kind as for an issue upload. A new artifact's name and reference key each have a %d-byte ",
			maxNewArtifactKeyBytes) +
		"bound.\n\n" +
		"An ask block must have one or more paragraphs followed by at most one final bullet list. A new " +
		"version checks the asks it creates or changes. An invalid ask block gives 400 INVALID_ASK_BLOCK. A " +
		"check block that breaks a ci_check rule gives 400 INVALID_CI_CHECK.\n\n" +
		fmt.Sprintf("An upload gives 413 CAP_EXCEEDED above %d MiB for Markdown or 25 MiB for a file. It also refuses more ",
			pmdoc.MaxDocumentBytes>>20) +
		"than 65,536 weighted Markdown elements and reports the line that exceeds the bound. A replacement " +
		"above the stored Markdown byte or element limit is refused if it also grows that measure. Formatting " +
		"above 1,048,576 items in one update gives 413 CAP_EXCEEDED and names the item count.\n\n" +
		"ygo can decode up to 1,048,576 items in an update. A live document retains items deleted by prior " +
		"versions, so repeated uploads can reach the limit even with small text. When the replacement would " +
		"exceed it and no process may hold its room, Dispatch replaces the stored history with a single " +
		"update. It keeps saved versions, block IDs, anchors and margin records.\n\n" +
		"If a process may hold an open room, Dispatch instead gives 413 CAP_EXCEEDED and gives the cause and " +
		"next step. Close the document in all browsers and wait two minutes if a room is open. Wait two " +
		"minutes if a live process did not answer or could not be asked. Wait for deployment to finish if " +
		"another build is live. Read the document again before uploading if another rebuild is in progress. A " +
		"room that starts loading after its process answered is not covered. A stale listener can hide a live " +
		"process from the count. Edits a room accepts before its replacement close do not reach storage.\n\n" +
		"If the configured bucket rejects the file, Dispatch gives 502 FILE_STORE_UNAVAILABLE and writes no " +
		"version.",
	Handler:    (*server).uploadProjectArtifact,
	Successor:  successorIs(http.MethodPost, "/projects/{key}/artifacts"),
	WriteClass: scopeProject,
	Shape: routeShape{
		Status: http.StatusCreated, Response: artifactUploadResponse{},
		Request: jsonArtifactUpload{}, Multipart: true,
		// A project document has no issue state to report, so its write advice is the
		// document half alone (artifacts.go, the withRawAdvice arm).
		Advice: documentWriteAdvice{},
	},
})
