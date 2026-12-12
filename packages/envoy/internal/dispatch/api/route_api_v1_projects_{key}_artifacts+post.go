package api

import (
	"fmt"
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/projects/{key}/artifacts",
	Auth:    authAny,
	Description: "Upload a project document or file (JSON or multipart); a file's kind is read from its bytes, and a new artifact's name held to its bound, as an issue upload's are, and the command bar's in-process conditions hold as on an issue upload (409 DOCUMENT_CHANGED, 409 DOCUMENT_EXISTS). The answer's previous_version is, as an issue upload's, the version the upload wrote its next version over (null where it made the artifact). A new version that is not a person's own and leaves out or retypes the block of an answered ask is 409 ANSWERED_ASK_KEPT, as POST /api/v1/artifacts/{id}/edits answers it, and writes no version. An upload under the name or slug of a retired document, which takes no new text, is 409 DOCUMENT_RETIRED and writes nothing." +
		"\n\n" +
		"An upload creates or versions an artifact owned by the project, with no issue. Dispatch determines " +
		fmt.Sprintf("the kind as for an issue upload. A new artifact's name and reference key each have a %d-byte ",
			maxNewArtifactKeyBytes) +
		"bound.\n\n" +
		"An ask block must have one or more paragraphs followed by at most one final bullet list. A new " +
		"version checks the asks it creates or changes. An invalid ask block gives 400 INVALID_ASK_BLOCK. A " +
		"check block that breaks a ci_check or ci_repo rule gives 400 INVALID_CI_CHECK.\n\n" +
		artifactUploadLimitsDescription +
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
