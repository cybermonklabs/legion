package api

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The projects of the uploads family's states: matrixUploads, public, and matrixUploadsPrivate,
// private and owned by brokerTestPerson, which holds one issue.
const (
	matrixUploads        = "MXUPL"
	matrixUploadsPrivate = "MXUPLP"
)

// The issues the uploads family's fill files in matrixUploads, by their number there, each the
// owner one upload state is asked on.
const (
	matrixUploadEmpty = iota + 1
	matrixUploadText
	matrixUploadClosed
	matrixUploadDeleted
	matrixUploadRetired
	matrixUploadDecisions
	matrixUploadBlank
	matrixUploadReplaced
	matrixUploadReplacedNamingAToken
	matrixUploadFirstNamingAToken
	matrixUploadEmptyToken
	matrixUploadRoleName
	matrixUploadLongName
	matrixUploadOverAFile
	matrixUploadActor
)

// matrixUpload is the key of the issue numbered number in matrixUploads.
func matrixUpload(number int) string {
	return matrixUploads + "-" + strconv.Itoa(number)
}

// The names of the artifacts the uploads family's fill writes: the document each of
// matrixUploadBlank, matrixUploadReplaced and matrixUploadReplacedNamingAToken holds, the deleted
// document of matrixUploadDeleted, the retired one of matrixUploadRetired, and the text file of
// matrixUploadOverAFile.
const (
	matrixStandingDocument = "standing-notes.md"
	matrixDeletedDocument  = "deleted-notes.md"
	matrixRetiredDocument  = "retired-notes.md"
	matrixUploadedFile     = "matrix-file.txt"
)

// matrixStaleToken is a document token no version the fixture holds carries.
var matrixStaleToken = "sha256:" + strings.Repeat("0", 64)

var _ = registerCapabilityMatrixFamily(capabilityMatrixFamily{
	name:    "uploads",
	private: matrixUploadsPrivate,
	public:  matrixUploads,
	fill:    fillCapabilityMatrixUploads,
	cases:   capabilityMatrixUploadsCases,
})

func TestCapabilityMatrixUploads(t *testing.T) {
	t.Parallel()
	runCapabilityMatrix(t, "uploads")
}

// fillCapabilityMatrixUploads files the uploads family's states: matrixUploads' issues in the
// order of their constants and the private project's one issue, the documents and the file they
// hold, the deleted and the retired document, the closed issue, and then matrixUploadsPrivate made
// private.
func fillCapabilityMatrixUploads(t *testing.T, fill capabilityMatrixFill) error {
	for _, project := range []string{matrixUploads, matrixUploadsPrivate} {
		requireTaken(t, "create project "+project, fill.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}), http.StatusCreated)
	}
	for number := matrixUploadEmpty; number <= matrixUploadActor; number++ {
		issue := map[string]any{"project": matrixUploads, "title": fmt.Sprintf("The owner of upload state %d", number), "force": true}
		if created := createdIssue(t, "file "+matrixUpload(number), fill.asPerson(t, http.MethodPost, "/api/v1/issues", issue)); created.Key != matrixUpload(number) {
			return fmt.Errorf("filed %s, want %s", created.Key, matrixUpload(number))
		}
	}
	createdIssue(t, "file the private project's issue", fill.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": matrixUploadsPrivate, "title": "An issue of a private project an upload names", "force": true,
	}))
	document := func(number int, name string) string {
		t.Helper()
		response := fill.asPerson(t, http.MethodPost, "/api/v1/issues/"+matrixUpload(number)+"/artifacts", map[string]any{"name": name, "content": "# Standing notes\n\nThe text an upload replaces.\n"})
		requireTaken(t, "upload "+name+" to "+matrixUpload(number), response, http.StatusCreated)
		return decodeBody[artifactUploadResponse](t, response).Artifact.ID
	}
	for _, number := range []int{matrixUploadBlank, matrixUploadReplaced, matrixUploadReplacedNamingAToken} {
		document(number, matrixStandingDocument)
	}
	markDeleted(t, fill.database, document(matrixUploadDeleted, matrixDeletedDocument), 1)
	retireTestDocument(t, fill.database, document(matrixUploadRetired, matrixRetiredDocument))
	requireTaken(t, "upload "+matrixUploadedFile, multipartRequest(t, fill.handler, "/api/v1/issues/"+matrixUpload(matrixUploadOverAFile)+"/artifacts",
		map[string]string{"name": matrixUploadedFile}, matrixUploadedFile, "text/plain", []byte("A text file a markdown upload names.\n"), brokerTestPerson), http.StatusCreated)
	requireTaken(t, "close "+matrixUpload(matrixUploadClosed), fill.asPerson(t, http.MethodPatch, "/api/v1/issues/"+matrixUpload(matrixUploadClosed), map[string]any{"status": "done"}), http.StatusOK)
	tx, err := fill.database.Pool.Begin(fill.ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(fill.ctx) }()
	by := model.Actor{Kind: "user", ID: brokerTestPerson}
	if _, _, err := access.SetOwner(fill.ctx, tx, fill.deps.Events, matrixUploadsPrivate, brokerTestPerson, by); err != nil {
		return err
	}
	if _, _, err := access.SetVisibility(fill.ctx, tx, fill.deps.Events, matrixUploadsPrivate, model.ProjectPrivate, by); err != nil {
		return err
	}
	return tx.Commit(fill.ctx)
}

// matrixUploadsPrivateReaders is the want of each class that a private project's upload does not
// answer as a target the class cannot read: its owner at a browser, whose upload is taken, and the
// token that names one project, which the project scope refuses before any read.
var matrixUploadsPrivateReaders = map[string]matrixWant{
	"browser": wantAllowed(), "project-scoped": wantDenied("PROJECT_SCOPE"),
}

// matrixProjectScoped is the denial of a project the token naming one project does not name, a
// missing one among them, which the project scope refuses before the path's project is read.
var matrixProjectScoped = map[string]matrixWant{"project-scoped": wantDenied("PROJECT_SCOPE")}

// matrixAgentUploadWant is the want of an upload to the caller's own conversation: a class whose
// credential proves no session fills no route of dispatch_artifact (a ROUTE_NOT_CHOSEN gap), a
// layer's denial where one refuses the class, and otherwise the conversation's refusal of the
// markdown document every JSON upload stores (uploadKind).
func matrixAgentUploadWant(class credentialClass) matrixWant {
	if class.session == "" {
		return wantGap("ROUTE_NOT_CHOSEN")
	}
	return matrixIssuesWant(wantDenied("ARTIFACT_INPUT"), nil)(class)
}

// capabilityMatrixUploadsCases are the uploads family's cases: dispatch_artifact on each of its
// three routes, on the states the census's rules of the uploads refuse on. A case that sends a
// blank content sends it in policy, since a document the upload makes from nothing is the write a
// check can judge whole; one whose text the check leaves out sends it only in added, as a client
// sends no prose to a check.
var capabilityMatrixUploadsCases = []capabilityMatrixCase{
	{tool: "dispatch_artifact", state: "new-empty-document",
		targets: map[string]string{"issue": matrixUpload(matrixUploadEmpty)}, policy: map[string]any{"name": "matrix-notes.md", "content": ""},
		want: matrixIssuesWant(wantAllowed(), nil)},
	{tool: "dispatch_artifact", state: "new-document-with-text",
		targets: map[string]string{"issue": matrixUpload(matrixUploadText)}, policy: map[string]any{"name": "matrix-notes.md"},
		added: map[string]any{"content": "# Matrix notes\n\nText the check leaves out.\n"},
		want:  matrixIssuesWant(wantRuleAtCall("INVALID_MARKDOWN"), nil)},
	{tool: "dispatch_artifact", state: "closed-issue",
		targets: map[string]string{"issue": matrixUpload(matrixUploadClosed)}, policy: map[string]any{"name": "matrix-notes.md", "content": ""},
		want: matrixIssuesWant(wantDenied("ISSUE_CLOSED"), nil)},
	{tool: "dispatch_artifact", state: "deleted-document",
		targets: map[string]string{"issue": matrixUpload(matrixUploadDeleted)}, policy: map[string]any{"name": matrixDeletedDocument, "content": ""},
		want: matrixIssuesWant(wantDenied("ARTIFACT_DELETED"), nil)},
	{tool: "dispatch_artifact", state: "retired-document",
		targets: map[string]string{"issue": matrixUpload(matrixUploadRetired)}, policy: map[string]any{"name": matrixRetiredDocument, "content": ""},
		want: matrixIssuesWant(wantDenied("DOCUMENT_RETIRED"), nil)},
	{tool: "dispatch_artifact", state: "decisions-document",
		targets: map[string]string{"issue": matrixUpload(matrixUploadDecisions)}, policy: map[string]any{"name": "decisions.md", "content": ""},
		want: matrixIssuesWant(wantDenied("DECISIONS_ARE_NODES"), nil)},
	{tool: "dispatch_artifact", state: "blank-over-a-document",
		targets: map[string]string{"issue": matrixUpload(matrixUploadBlank)}, policy: map[string]any{"name": matrixStandingDocument, "content": ""},
		want: matrixIssuesWant(wantDenied("ARTIFACT_INPUT"), nil)},
	{tool: "dispatch_artifact", state: "replace-a-document",
		targets: map[string]string{"issue": matrixUpload(matrixUploadReplaced)}, policy: map[string]any{"name": matrixStandingDocument},
		added: map[string]any{"content": "# Standing notes\n\nThe text the check leaves out.\n"},
		want:  matrixIssuesWant(wantRuleAtCall("ARTIFACT_INPUT"), nil)},
	{tool: "dispatch_artifact", state: "replace-naming-a-token",
		targets: map[string]string{"issue": matrixUpload(matrixUploadReplacedNamingAToken)},
		policy:  map[string]any{"name": matrixStandingDocument, "content": "# Standing notes\n\nA replacement.\n", "precondition": map[string]any{"document": matrixStaleToken}},
		want:    matrixIssuesWant(wantRuleAtCall("PRECONDITION_FAILED"), nil)},
	{tool: "dispatch_artifact", state: "first-upload-naming-a-token",
		targets: map[string]string{"issue": matrixUpload(matrixUploadFirstNamingAToken)},
		policy:  map[string]any{"name": "matrix-notes.md", "content": "", "precondition": map[string]any{"document": matrixStaleToken}},
		want:    matrixIssuesWant(wantDenied("PRECONDITION_FAILED"), nil)},
	{tool: "dispatch_artifact", state: "empty-precondition-token",
		targets: map[string]string{"issue": matrixUpload(matrixUploadEmptyToken)},
		policy:  map[string]any{"name": "matrix-notes.md", "content": "", "precondition": map[string]any{"document": ""}},
		want:    matrixIssuesWant(wantDenied("INVALID_PRECONDITION"), nil)},
	{tool: "dispatch_artifact", state: "role-document-name",
		targets: map[string]string{"issue": matrixUpload(matrixUploadRoleName)}, policy: map[string]any{"name": "plan.md", "content": ""},
		want: matrixIssuesWant(wantDenied("ARTIFACT_ROLE_NAME"), nil)},
	{tool: "dispatch_artifact", state: "key-past-its-bound",
		targets: map[string]string{"issue": matrixUpload(matrixUploadLongName)}, policy: map[string]any{"name": strings.Repeat("a", maxNewArtifactKeyBytes), "content": ""},
		want: matrixIssuesWant(wantDenied("INVALID_ARTIFACT"), nil)},
	{tool: "dispatch_artifact", state: "markdown-over-a-file",
		targets: map[string]string{"issue": matrixUpload(matrixUploadOverAFile)}, policy: map[string]any{"name": matrixUploadedFile, "content": ""},
		want: matrixIssuesWant(wantDenied("ARTIFACT_KIND_MISMATCH"), nil)},
	{tool: "dispatch_artifact", state: "actor-of-another-session",
		targets: map[string]string{"issue": matrixUpload(matrixUploadActor)}, policy: map[string]any{"name": "matrix-notes.md", "content": "", "actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixIssuesWant(wantAllowed(), matrixProvingSession),
		// The upload reads its issue before its actor, and answers an issue its caller does not see
		// 404 ISSUE_NOT_FOUND.
		restricted: new(wantTargetNotReadable())},
	{tool: "dispatch_artifact", state: "private-issue",
		targets: map[string]string{"issue": matrixUploadsPrivate + "-1"}, policy: map[string]any{"name": "matrix-notes.md", "content": ""},
		want: matrixIssuesWant(wantTargetNotReadable(), matrixUploadsPrivateReaders), unseen: &matrixUnseenTarget},
	{tool: "dispatch_artifact", state: "project-document",
		targets: map[string]string{"project": matrixUploads}, policy: map[string]any{"name": "matrix-project-notes.md", "content": ""},
		want: matrixIssuesWant(wantAllowed(), nil)},
	{tool: "dispatch_artifact", state: "missing-project",
		targets: map[string]string{"project": "MXUPLNONE"}, policy: map[string]any{"name": "matrix-project-notes.md", "content": ""},
		want: matrixIssuesWant(wantTargetNotReadable(), matrixProjectScoped)},
	{tool: "dispatch_artifact", state: "private-project",
		targets: map[string]string{"project": matrixUploadsPrivate}, policy: map[string]any{"name": "matrix-project-notes.md", "content": ""},
		want: matrixIssuesWant(wantTargetNotReadable(), matrixUploadsPrivateReaders), unseen: &matrixUnseenTarget},
	{tool: "dispatch_artifact", state: "agent-conversation",
		policy: map[string]any{"name": "matrix-agent-notes.md", "content": ""},
		want:   matrixAgentUploadWant,
		// An agent's conversation is no project's, so no project's reads decide it: the
		// conversation refuses the markdown document, as it refuses every class with a session.
		restricted: new(wantDenied("ARTIFACT_INPUT"))},
}

var _ = capabilityMatrixStates{
	"api.sessionActorOf":              {cases: []string{"dispatch_artifact/actor-of-another-session"}},
	"api.refuseClosed":                {cases: []string{"dispatch_artifact/closed-issue"}},
	"api.artifactDeletedError":        {cases: []string{"dispatch_artifact/deleted-document"}},
	"api.retiredDocumentRefusal":      {cases: []string{"dispatch_artifact/retired-document"}},
	"api.decisionsAreNodes":           {cases: []string{"dispatch_artifact/decisions-document"}},
	"api.newArtifactKeyRefusal":       {cases: []string{"dispatch_artifact/key-past-its-bound"}},
	"api.server.uploadDestinationOf":  {cases: []string{"dispatch_artifact/markdown-over-a-file"}},
	"api.firstUploadTokenRefusal":     {cases: []string{"dispatch_artifact/first-upload-naming-a-token"}},
	"docs.ValidateUploadPrecondition": {cases: []string{"dispatch_artifact/empty-precondition-token"}},
	"api.fileUnderRoleNameRefusal": {noInput: "dispatch_artifact's bindings send a JSON body, which an upload stores as a markdown document (uploadKind), " +
		"so no planned step uploads the file or the image fileUnderRoleNameRefusal refuses under a role document's slug"},
	"api.server.refuseUploadBeforeItsObject": {noInput: "dispatch_artifact's bindings send a JSON body, which an upload stores as a markdown document (uploadKind), " +
		"so no planned step uploads the file or the image whose object putUploadedFile writes"},
	"api.fileBaseRefusal": {noInput: "dispatch_artifact's bindings send a JSON body, which an upload stores as a markdown document (uploadKind), " +
		"so no planned step names the token of a file's or an image's version"},
}
