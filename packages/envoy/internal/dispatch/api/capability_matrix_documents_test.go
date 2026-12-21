package api

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The projects of the documents family's states: matrixDocuments, public, and
// matrixDocumentsPrivate, private and owned by brokerTestPerson.
const (
	matrixDocuments        = "MXDOC"
	matrixDocumentsPrivate = "MXDOCP"
)

// The issues the documents family's fill files in matrixDocuments, by their number there:
// matrixDocumentsOpen holds every document the cases write but the closed issue's, its spec among
// them; matrixDocumentsClosed is closed with a document and a plan; matrixDocumentsSpecRoot is the
// root of The Spec on this family's servers, and matrixDocumentsBrokenSpec, its child, holds a
// spec that breaks the form of The Spec.
const (
	matrixDocumentsOpen = iota + 1
	matrixDocumentsClosed
	matrixDocumentsSpecRoot
	matrixDocumentsBrokenSpec
)

// matrixDocumentIssue is the key of the issue numbered number in matrixDocuments.
func matrixDocumentIssue(number int) string {
	return matrixDocuments + "-" + strconv.Itoa(number)
}

// The documents the documents family's fill makes, by their names.
const (
	matrixEdited          = "edited.md"
	matrixRetired         = "retired.md"
	matrixRetiredDecision = "decisions.md"
	matrixAttachment      = "attachment.txt"
	matrixApproved        = "approved.md"
	matrixApprovedByActor = "approved-by-an-actor.md"
	matrixWaiting         = "waiting.md"
	matrixPlan            = "plan.md"
	matrixUntouched       = "untouched.md"
	matrixWritten         = "written.md"
	matrixMarked          = "marked.md"
	matrixClosedDocument  = "closed.md"
	matrixProjectDocument = "project.md"
	matrixPrivateDocument = "private.md"
)

// matrixDocumentOf is the lookup of a case naming, as its artifact, the document the fill made as
// name for owner, an issue or a project, whose id the database drew.
func matrixDocumentOf(owner, name string) map[string]string {
	return map[string]string{"artifact": fmt.Sprintf(
		`select id::text from artifacts where coalesce(issue_key, project_key) = '%s' and slug = '%s'`, owner, model.ArtifactSlug(name))}
}

// matrixDocument is matrixDocumentOf the open issue, which holds most documents the cases name.
func matrixDocument(name string) map[string]string {
	return matrixDocumentOf(matrixDocumentIssue(matrixDocumentsOpen), name)
}

// matrixSpecOf is the lookup of a case naming, as its artifact, the spec of the issue key.
func matrixSpecOf(key string) map[string]string {
	return map[string]string{"artifact": fmt.Sprintf(`select id::text from artifacts where issue_key = '%s' and is_primary`, key)}
}

// matrixWaitingSummary is the summary of the approval request the fill opens over matrixWaiting,
// which waits on the human.
const matrixWaitingSummary = "The matrix's first summary of what the human approves."

var _ = registerCapabilityMatrixFamily(capabilityMatrixFamily{
	name:    "documents",
	private: matrixDocumentsPrivate,
	public:  matrixDocuments,
	options: func(*testing.T) testServerOptions {
		return testServerOptions{specRoots: matrixDocumentIssue(matrixDocumentsSpecRoot)}
	},
	fill:  fillCapabilityMatrixDocuments,
	cases: capabilityMatrixDocumentsCases,
})

func TestCapabilityMatrixDocuments(t *testing.T) {
	t.Parallel()
	runCapabilityMatrix(t, "documents")
}

// fillCapabilityMatrixDocuments files the documents family's states: the issues of
// matrixDocuments in the order of their constants, their documents, the project's document, the
// private project's issue and document, then the open approval request over matrixWaiting, the
// deleted mark of matrixMarked, the two retired documents, the closed issue, and the private
// project made private. Then it reads each case's lookup, so one that finds no row fails the fill
// naming its case.
func fillCapabilityMatrixDocuments(t *testing.T, fill capabilityMatrixFill) error {
	for _, project := range []string{matrixDocuments, matrixDocumentsPrivate} {
		requireTaken(t, "create project "+project, fill.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}), http.StatusCreated)
	}
	ids := map[string]string{}
	broken := formFaults[0]
	for number, issue := range []map[string]any{
		matrixDocumentsOpen:       {"title": "An open issue whose documents the matrix writes", "spec": "# Spec\n\nThe spec of the matrix's documents.\n"},
		matrixDocumentsClosed:     {"title": "A closed issue with a document"},
		matrixDocumentsSpecRoot:   {"title": "The root of the matrix's Spec", "spec": "# The Spec\n\nThe design of the matrix.\n"},
		matrixDocumentsBrokenSpec: {"title": "A spec that breaks the form", "spec": broken.document(broken.broken), "parent": matrixDocumentIssue(matrixDocumentsSpecRoot)},
	} {
		if number == 0 {
			continue
		}
		issue["project"], issue["force"] = matrixDocuments, true
		created := createdIssue(t, "file "+matrixDocumentIssue(number), fill.asPerson(t, http.MethodPost, "/api/v1/issues", issue))
		if created.Key != matrixDocumentIssue(number) {
			return fmt.Errorf("filed %s, want %s", created.Key, matrixDocumentIssue(number))
		}
		if created.PrimaryArtifactID != "" {
			ids["the spec of "+created.Key] = created.PrimaryArtifactID
		}
	}
	private := createdIssue(t, "file the private issue", fill.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": matrixDocumentsPrivate, "title": "Private documents", "force": true,
	}))
	document := func(owner, name, content string) string {
		body := map[string]any{"name": name}
		if content != "" {
			body["content"] = content
		}
		response := fill.asPerson(t, http.MethodPost, owner+"/artifacts", body)
		requireTaken(t, "make "+name+" of "+owner, response, http.StatusCreated)
		return decodeBody[uploadedArtifact](t, response).Artifact.ID
	}
	open := "/api/v1/issues/" + matrixDocumentIssue(matrixDocumentsOpen)
	for _, made := range []struct{ name, content string }{
		{matrixEdited, "# Edited\n\nalpha bravo charlie\n"},
		{matrixRetired, "# Retired\n\nWords the retirement keeps.\n"},
		{"decisions-draft.md", "# Decisions\n\nWords an earlier build's decisions document held.\n"},
		{matrixApproved, "# Approved\n\nWhat the matrix asks the human to approve.\n"},
		{matrixApprovedByActor, "# Approved by an actor\n\nWhat a session asks the human to approve.\n"},
		{matrixWaiting, "# Waiting\n\nWhat the human reads now.\n"},
		{matrixPlan, "# Plan\n\nThe matrix's plan.\n"},
		{matrixUntouched, ""},
		{matrixWritten, "# Written\n\nWords somebody wrote.\n"},
		{matrixMarked, "# Marked\n\nWords an earlier build's delete marked.\n"},
	} {
		ids[made.name] = document(open, made.name, made.content)
	}
	ids[matrixRetiredDecision] = ids["decisions-draft.md"]
	ids[matrixAttachment] = apitest.SeedRoleDocumentAsFile(t, fill.database.Pool, matrixDocumentIssue(matrixDocumentsOpen),
		matrixAttachment, "file", "text/plain", []byte("A file the matrix names.\n"))
	closed := "/api/v1/issues/" + matrixDocumentIssue(matrixDocumentsClosed)
	ids[matrixClosedDocument] = document(closed, matrixClosedDocument, "# Closed\n\nWords of a closed issue.\n")
	ids["the closed issue's "+matrixPlan] = document(closed, matrixPlan, "# Plan\n\nThe closed issue's plan.\n")
	ids[matrixProjectDocument] = document("/api/v1/projects/"+matrixDocuments, matrixProjectDocument, "# Project\n\nThe project's own words.\n")
	ids[matrixPrivateDocument] = document("/api/v1/issues/"+private.Key, matrixPrivateDocument, "# Private\n\nWords of a private project.\n")
	settled := make([]string, 0, len(ids))
	for _, id := range ids {
		settled = append(settled, id)
	}
	awaitSettled(t, fill.database, settled...)

	requireTaken(t, "request the approval of "+matrixWaiting, fill.asPerson(t, http.MethodPost, "/api/v1/artifacts/"+ids[matrixWaiting]+"/approval-requests",
		map[string]any{"summary": matrixWaitingSummary}), http.StatusCreated)
	markDeleted(t, fill.database, ids[matrixMarked], 1)
	if err := fill.exec("the decisions document an earlier build made", `update artifacts set slug = 'decisions-md', name = $2 where id = $1::uuid`,
		ids[matrixRetiredDecision], matrixRetiredDecision); err != nil {
		return err
	}
	retireTestDocument(t, fill.database, ids[matrixRetired])
	retireTestDocument(t, fill.database, ids[matrixRetiredDecision])
	requireTaken(t, "close "+matrixDocumentIssue(matrixDocumentsClosed), fill.asPerson(t, http.MethodPatch, closed, map[string]any{"status": "done"}), http.StatusOK)

	tx, err := fill.database.Pool.Begin(fill.ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(fill.ctx) }()
	by := model.Actor{Kind: "user", ID: brokerTestPerson}
	if _, _, err := access.SetOwner(fill.ctx, tx, fill.deps.Events, matrixDocumentsPrivate, brokerTestPerson, by); err != nil {
		return err
	}
	if _, _, err := access.SetVisibility(fill.ctx, tx, fill.deps.Events, matrixDocumentsPrivate, model.ProjectPrivate, by); err != nil {
		return err
	}
	if err := tx.Commit(fill.ctx); err != nil {
		return err
	}
	for _, each := range capabilityMatrixDocumentsCases {
		for name, statement := range each.lookup {
			var id string
			if err := fill.database.Pool.QueryRow(fill.ctx, statement).Scan(&id); err != nil {
				return fmt.Errorf("look up the %s of %s on %s: %w", name, each.tool, each.state, err)
			}
		}
	}
	return nil
}

// matrixPersonScopeRequired is the refusal of each class whose credential does not hold the person
// scope, which the removal's row requires (OAuthScopes).
var matrixPersonScopeRequired = map[string]matrixWant{
	"project-scoped": wantDenied("OAUTH_SCOPE_REQUIRED"), "service-broker": wantDenied("OAUTH_SCOPE_REQUIRED"),
	"shared-agent": wantDenied("OAUTH_SCOPE_REQUIRED"), "service-token": wantDenied("OAUTH_SCOPE_REQUIRED"),
}

// matrixRemovalWant is want for a removal: its row's person scope is checked by a layer before the
// signed-in person, so each class whose credential does not hold it, a service's broker token
// among them, is refused there.
func matrixRemovalWant(want func(credentialClass) matrixWant) func(credentialClass) matrixWant {
	return func(class credentialClass) matrixWant {
		if refusal, refused := matrixPersonScopeRequired[class.name]; refused {
			return refusal
		}
		return want(class)
	}
}

// matrixPrivateDocumentWant is the want of each class of a step naming the private project's
// document: the project-scoped token's credential names another project, which the project scope
// refuses, and each class that does not read the project cannot read the document; reader is the
// want of the browser, the one class that reads it.
func matrixPrivateDocumentWant(reader matrixWant) func(credentialClass) matrixWant {
	return matrixIssuesWant(wantTargetNotReadable(), map[string]matrixWant{"browser": reader, "project-scoped": wantDenied("PROJECT_SCOPE")})
}

// matrixEditOps is an edit's one op, which appends a paragraph to the document.
var matrixEditOps = []any{map[string]any{"op": "insert", "after": "end", "markdown": "A paragraph the matrix adds."}}

// capabilityMatrixDocumentsCases are the documents family's cases: an edit, an approval request,
// a plan review, a restore and a removal of a document, each on the states the census's rules of
// their routes refuse on.
var capabilityMatrixDocumentsCases = []capabilityMatrixCase{
	{tool: "dispatch_doc_edit", state: "anchored-in-the-live-document",
		lookup: matrixDocument(matrixEdited), policy: map[string]any{"ops": matrixEditOps},
		want: matrixIssuesWant(wantRuleAtCall("TARGET_NOT_FOUND"), nil)},
	{tool: "dispatch_doc_edit", state: "under-a-precondition",
		lookup: matrixDocument(matrixEdited), policy: map[string]any{"ops": matrixEditOps, "precondition": map[string]any{"document": "sha256:the-matrix-read-another"}},
		want: matrixIssuesWant(wantRuleAtCall("PRECONDITION_FAILED"), nil)},
	{tool: "dispatch_doc_edit", state: "replace-naming-no-with",
		lookup: matrixDocument(matrixEdited), policy: map[string]any{"ops": []any{map[string]any{"op": "replace", "find": "alpha"}}},
		want:       matrixIssuesWant(wantDenied("REPLACE_FIELDS"), nil),
		restricted: matrixBodyBeforeTheTarget("REPLACE_FIELDS")},
	{tool: "dispatch_doc_edit", state: "deleted",
		lookup: matrixDocument(matrixMarked), policy: map[string]any{"ops": matrixEditOps},
		want: matrixIssuesWant(wantDenied("ARTIFACT_DELETED"), nil)},
	{tool: "dispatch_doc_edit", state: "of-a-closed-issue",
		lookup: matrixClosedIssueDocument(matrixClosedDocument), policy: map[string]any{"ops": matrixEditOps},
		want: matrixIssuesWant(wantDenied("ISSUE_CLOSED"), nil)},
	{tool: "dispatch_doc_edit", state: "retired",
		lookup: matrixDocument(matrixRetired), policy: map[string]any{"ops": matrixEditOps},
		want: matrixIssuesWant(wantDenied("DOCUMENT_RETIRED"), nil)},
	{tool: "dispatch_doc_edit", state: "retired-decisions",
		lookup: matrixDocument(matrixRetiredDecision), policy: map[string]any{"ops": matrixEditOps},
		want: matrixIssuesWant(wantDenied("DECISIONS_ARE_NODES"), nil)},
	{tool: "dispatch_doc_edit", state: "not-a-document",
		lookup: matrixDocument(matrixAttachment), policy: map[string]any{"ops": matrixEditOps},
		want: matrixIssuesWant(wantDenied("NOT_DOCUMENT"), nil)},
	{tool: "dispatch_doc_edit", state: "actor-of-another-session",
		lookup: matrixDocument(matrixEdited), policy: map[string]any{"ops": matrixEditOps, "actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixIssuesWant(wantRuleAtCall("TARGET_NOT_FOUND"), matrixProvingSession)},
	{tool: "dispatch_doc_edit", state: "private-project",
		lookup: matrixPrivateProjectDocument, policy: map[string]any{"ops": matrixEditOps},
		want: matrixPrivateDocumentWant(wantRuleAtCall("TARGET_NOT_FOUND"))},

	{tool: "dispatch_request_approval", state: "opens-a-request",
		lookup: matrixDocument(matrixApproved), policy: map[string]any{"summary": "The matrix asks the human to approve this."},
		want: matrixIssuesWant(wantAllowed(), nil)},
	{tool: "dispatch_request_approval", state: "blank-summary",
		lookup: matrixDocument(matrixApproved), policy: map[string]any{"summary": "   "},
		want: matrixIssuesWant(wantDenied("SUMMARY_INPUT"), nil)},
	{tool: "dispatch_request_approval", state: "summary-past-the-bound",
		lookup: matrixDocument(matrixApproved), policy: map[string]any{"summary": strings.Repeat("a", contracts.DispatchEventBodyMax+1)},
		want: matrixIssuesWant(wantDenied("CAP_EXCEEDED"), nil)},
	{tool: "dispatch_request_approval", state: "deleted",
		lookup: matrixDocument(matrixMarked), policy: map[string]any{"summary": "A deleted document's approval."},
		want: matrixIssuesWant(wantDenied("ARTIFACT_DELETED"), nil)},
	{tool: "dispatch_request_approval", state: "of-a-closed-issue",
		lookup: matrixClosedIssueDocument(matrixClosedDocument), policy: map[string]any{"summary": "A closed issue's approval."},
		want: matrixIssuesWant(wantDenied("ISSUE_CLOSED"), nil)},
	{tool: "dispatch_request_approval", state: "a-plan",
		lookup: matrixDocument(matrixPlan), policy: map[string]any{"summary": "A plan's approval."},
		want: matrixIssuesWant(wantDenied("PLAN_APPROVED_BY_REVIEW"), nil)},
	{tool: "dispatch_request_approval", state: "verification-beside-no-spec",
		lookup: matrixDocument(matrixEdited), policy: map[string]any{"summary": "Approve it with its Verification.", "include_verification": true},
		want: matrixIssuesWant(wantDenied("NOT_SPEC_DOCUMENT"), nil)},
	{tool: "dispatch_request_approval", state: "spec-with-no-verification",
		lookup: matrixSpecOf(matrixDocumentIssue(matrixDocumentsOpen)), policy: map[string]any{"summary": "Approve the spec with its Verification.", "include_verification": true},
		want: matrixIssuesWant(wantDenied("NO_VERIFICATION_DOCUMENT"), nil)},
	{tool: "dispatch_request_approval", state: "not-a-document",
		lookup: matrixDocument(matrixAttachment), policy: map[string]any{"summary": "A file's approval."},
		want: matrixIssuesWant(wantDenied("NOT_DOCUMENT"), nil)},
	{tool: "dispatch_request_approval", state: "waits-on-the-human",
		lookup: matrixDocument(matrixWaiting), policy: map[string]any{"summary": "Another summary of what the human approves."},
		want: matrixIssuesWant(wantDenied("APPROVAL_WAITS_ON_HUMAN"), nil)},
	{tool: "dispatch_request_approval", state: "breaks-the-form",
		lookup: matrixSpecOf(matrixDocumentIssue(matrixDocumentsBrokenSpec)), policy: map[string]any{"summary": "Approve a spec that breaks the form."},
		want: matrixIssuesWant(wantDenied("SPEC_FORM"), nil)},
	{tool: "dispatch_request_approval", state: "actor-of-another-session",
		lookup: matrixDocument(matrixApprovedByActor), policy: map[string]any{"summary": "A session asks for this approval.", "actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixIssuesWant(wantAllowed(), matrixProvingSession),
		// The approval request reads its document before its actor, and answers a document its
		// caller does not see 404 ARTIFACT_NOT_FOUND.
		restricted: new(wantTargetNotReadable())},
	{tool: "dispatch_request_approval", state: "private-project",
		lookup: matrixPrivateProjectDocument, policy: map[string]any{"summary": "A private document's approval."},
		want: matrixPrivateDocumentWant(wantAllowed())},

	{tool: "dispatch_plan_approve", state: "reviews-the-plan",
		lookup: matrixDocument(matrixPlan), policy: map[string]any{"version": 1}, withheld: matrixOpenIssueArgument,
		want: matrixIssuesWant(wantAllowed(), nil)},
	{tool: "dispatch_plan_approve", state: "past-the-latest-version",
		lookup: matrixDocument(matrixPlan), policy: map[string]any{"version": 9}, withheld: matrixOpenIssueArgument,
		want: matrixIssuesWant(wantDenied("INVALID_REVIEW"), nil)},
	{tool: "dispatch_plan_approve", state: "not-the-plan",
		lookup: matrixDocument(matrixEdited), policy: map[string]any{"version": 1}, withheld: matrixOpenIssueArgument,
		want: matrixIssuesWant(wantDenied("NOT_PLAN_DOCUMENT"), nil)},
	{tool: "dispatch_plan_approve", state: "of-a-closed-issue",
		lookup: matrixClosedIssueDocument(matrixPlan), policy: map[string]any{"version": 1},
		withheld: map[string]any{"issue": matrixDocumentIssue(matrixDocumentsClosed)},
		want:     matrixIssuesWant(wantDenied("ISSUE_CLOSED"), nil)},
	{tool: "dispatch_plan_approve", state: "deleted",
		lookup: matrixDocument(matrixMarked), policy: map[string]any{"version": 1}, withheld: matrixOpenIssueArgument,
		want: matrixIssuesWant(wantDenied("ARTIFACT_DELETED"), nil)},
	{tool: "dispatch_plan_approve", state: "actor-of-another-session",
		lookup: matrixDocument(matrixPlan), policy: map[string]any{"version": 1, "actor": matrixOtherSession}, withheld: matrixOpenIssueArgument,
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixIssuesWant(wantAllowed(), matrixProvingSession)},
	{tool: "dispatch_plan_approve", state: "private-project",
		lookup: matrixPrivateProjectDocument, policy: map[string]any{"version": 1}, withheld: map[string]any{"issue": matrixPrivateIssue},
		want: matrixPrivateDocumentWant(wantDenied("NOT_PLAN_DOCUMENT"))},

	{tool: "dispatch_artifact_restore", state: "live",
		lookup: matrixDocument(matrixEdited),
		want:   matrixIssuesWant(wantDenied("RESTORE_NOT_AVAILABLE"), nil)},
	{tool: "dispatch_artifact_restore", state: "deleted",
		lookup: matrixDocument(matrixMarked),
		want:   matrixIssuesWant(wantDenied("RESTORE_NOT_AVAILABLE"), nil)},
	{tool: "dispatch_artifact_restore", state: "not-a-document",
		lookup: matrixDocument(matrixAttachment),
		want:   matrixIssuesWant(wantDenied("ARTIFACT_KIND_MISMATCH"), nil)},
	{tool: "dispatch_artifact_restore", state: "actor-of-another-session",
		lookup: matrixDocument(matrixEdited), policy: map[string]any{"actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixIssuesWant(wantDenied("RESTORE_NOT_AVAILABLE"), matrixProvingSession)},
	{tool: "dispatch_artifact_restore", state: "private-project",
		lookup: matrixPrivateProjectDocument,
		want:   matrixPrivateDocumentWant(wantDenied("RESTORE_NOT_AVAILABLE"))},

	{tool: "dispatch_artifact_delete", state: "untouched",
		lookup: matrixDocument(matrixUntouched),
		want:   matrixRemovalWant(matrixIssuesWant(wantAllowed(), nil))},
	{tool: "dispatch_artifact_delete", state: "deleted",
		lookup: matrixDocument(matrixMarked),
		want:   matrixRemovalWant(matrixIssuesWant(wantAllowed(), nil))},
	{tool: "dispatch_artifact_delete", state: "of-a-closed-issue",
		lookup: matrixClosedIssueDocument(matrixClosedDocument),
		want:   matrixRemovalWant(matrixIssuesWant(wantDenied("ISSUE_CLOSED"), nil))},
	{tool: "dispatch_artifact_delete", state: "the-spec",
		lookup: matrixSpecOf(matrixDocumentIssue(matrixDocumentsOpen)),
		want:   matrixRemovalWant(matrixIssuesWant(wantDenied("ARTIFACT_NOT_UNTOUCHED"), nil))},
	{tool: "dispatch_artifact_delete", state: "not-a-document",
		lookup: matrixDocument(matrixAttachment),
		want:   matrixRemovalWant(matrixIssuesWant(wantDenied("ARTIFACT_NOT_UNTOUCHED"), nil))},
	{tool: "dispatch_artifact_delete", state: "a-project-document",
		lookup: matrixDocumentOf(matrixDocuments, matrixProjectDocument),
		want:   matrixRemovalWant(matrixIssuesWant(wantDenied("ARTIFACT_PROJECT_DOCUMENT"), nil))},
	{tool: "dispatch_artifact_delete", state: "written",
		lookup: matrixDocument(matrixWritten),
		want:   matrixRemovalWant(matrixIssuesWant(wantDenied("ARTIFACT_NOT_UNTOUCHED"), nil))},
	{tool: "dispatch_artifact_delete", state: "private-project",
		lookup: matrixPrivateProjectDocument,
		want:   matrixRemovalWant(matrixPrivateDocumentWant(wantDenied("ARTIFACT_NOT_UNTOUCHED")))},
}

// matrixPrivateIssue is the one issue the fill files in matrixDocumentsPrivate.
var matrixPrivateIssue = matrixDocumentsPrivate + "-1"

// matrixPrivateProjectDocument is the lookup of the document of matrixPrivateIssue.
var matrixPrivateProjectDocument = matrixDocumentOf(matrixPrivateIssue, matrixPrivateDocument)

// matrixClosedIssueDocument is matrixDocumentOf the closed issue.
func matrixClosedIssueDocument(name string) map[string]string {
	return matrixDocumentOf(matrixDocumentIssue(matrixDocumentsClosed), name)
}

// matrixOpenIssueArgument is the issue a plan review's call names beside the document, which the
// tool requires and the step's body does not declare.
var matrixOpenIssueArgument = map[string]any{"issue": matrixDocumentIssue(matrixDocumentsOpen)}

var _ = capabilityMatrixStates{
	"api.artifactDeletedError": {cases: []string{"dispatch_doc_edit/deleted", "dispatch_request_approval/deleted", "dispatch_plan_approve/deleted"}},
	"DELETE /api/v2/artifacts/{id} api.artifactDeletedError": {noFixture: "the removal reads its document with markWrite (artifactWriteRow) " +
		"and answers one an earlier build's delete marked 204 with nothing removed, so it never refuses it 410"},
	"api.decisionsAreNodes":      {cases: []string{"dispatch_doc_edit/retired-decisions"}},
	"api.retiredDocumentRefusal": {cases: []string{"dispatch_doc_edit/retired"}},
	"api.editedDocumentRefusal":  {cases: []string{"dispatch_doc_edit/not-a-document"}},
	"api.refuseClosed":           {cases: []string{"dispatch_doc_edit/of-a-closed-issue", "dispatch_request_approval/of-a-closed-issue", "dispatch_plan_approve/of-a-closed-issue", "dispatch_artifact_delete/of-a-closed-issue"}},
	"api.resolveDocumentReferenceMatch": {noInput: "dispatch_doc_edit, dispatch_request_approval and dispatch_plan_approve bind routes that name their document by {id} alone, " +
		"so the read of the document a step's path names (loadDocumentOfPath) never takes its {key} and {slug} branch"},
	"api.sessionActorOf": {cases: []string{"dispatch_doc_edit/actor-of-another-session", "dispatch_request_approval/actor-of-another-session",
		"dispatch_plan_approve/actor-of-another-session", "dispatch_artifact_restore/actor-of-another-session"}},
	"api.approvedDocumentRefusal":         {cases: []string{"dispatch_request_approval/not-a-document"}},
	"api.server.approvalRequestDocuments": {cases: []string{"dispatch_request_approval/a-plan", "dispatch_request_approval/verification-beside-no-spec"}},
	"api.server.verificationDocumentFor":  {cases: []string{"dispatch_request_approval/spec-with-no-verification"}},
	"api.readApprovalRenewal":             {cases: []string{"dispatch_request_approval/waits-on-the-human"}},
	"api.specFormResult.refusal":          {cases: []string{"dispatch_request_approval/breaks-the-form"}},
	"api.approvalQuestion":                {cases: []string{"dispatch_request_approval/summary-past-the-bound"}},
	"api.askWaitingOn": {noFixture: "it reads, by its id and state open, the request docs.OpenApprovalAskForDocuments found open in " +
		"the same transaction, under the owner's lock every close of an ask takes, and the check reads both on one snapshot, " +
		"so the request is open when it reads it"},
	"POST /api/v2/artifacts/{id}/approval-requests api.specFormMarkdown": {noFixture: "its 404 VERSION_NOT_FOUND is of a version the request names " +
		"that no row holds, and a request names the settled versions its documents' rows hold, none of which a write of this server deletes"},
	"POST /api/v2/artifacts/{id}/approval-requests api.SpecForm.approvedSpecTexts": {noFixture: "its 404 VERSION_NOT_FOUND is of an approved version " +
		"the request's documents name that no row holds, which no write of this server deletes"},
	"POST /api/v2/artifacts/{id}/approval-requests docs.ScanArtifact": {noFixture: "its 404 NOT_FOUND is of a document the request names " +
		"that no row holds: the path's document and its issue's Verification document, which the write reads just before (approvalRequestDocuments), " +
		"and those an open request names (renewedApprovalDocuments), which a removal refuses while any approval request names them (artifactIsUntouched)"},
	"refs.IssueDescendants": {noFixture: "its statement aggregates with no group by (select coalesce(array_agg(key order by key), '{}') " +
		"from descendants), which answers one row whatever the issues hold, so its Scan never answers pgx.ErrNoRows"},
	"api.planReviewDocumentRefusal": {cases: []string{"dispatch_plan_approve/not-the-plan"}},
	"api.planReviewVersionRefusal":  {cases: []string{"dispatch_plan_approve/past-the-latest-version"}},
	"api.deletedNotDocumentRefusal": {cases: []string{"dispatch_artifact_restore/not-a-document"}},
	"api.restoreRefusal":            {cases: []string{"dispatch_artifact_restore/live"}},
	"api.artifactRowIsUntouched":    {cases: []string{"dispatch_artifact_delete/the-spec", "dispatch_artifact_delete/a-project-document"}},
	"api.artifactIsUntouched":       {cases: []string{"dispatch_artifact_delete/written"}},
	"DELETE /api/v2/artifacts/{id} api.ownerStatus": {noFixture: "the removal's owner is the issue its document's row names (issueOwner), " +
		"so ownerStatus never meets an owner that names neither an issue nor a document, or both, which its 400 OWNER_INVALID refuses"},
	"DELETE /api/v2/artifacts/{id} api.routeScopeRefusal": {noFixture: "the row's OAuthScopes require the person scope, " +
		"which judgeStep's layer refuses 403 OAUTH_SCOPE_REQUIRED before the handler's own check (actingPerson) can"},
	"DELETE /api/v2/artifacts/{id} api.actingPersonOf": {noInput: "dispatch_artifact_delete's binding sends no session parameter, " +
		"so actingPersonOf never meets one naming another session than the credential proved"},
	"POST /api/v2/artifacts/{id}/restores api.actingPersonOf": {noInput: "dispatch_artifact_restore's binding sends no session parameter, " +
		"so actingPersonOf never meets one naming another session than the credential proved"},
}
