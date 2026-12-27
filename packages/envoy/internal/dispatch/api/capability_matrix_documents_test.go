package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
)

const (
	matrixDocuments        = "MXDOC"
	matrixDocumentsPrivate = "MXDOCP"
)

const (
	matrixDocumentsOpen = iota + 1
	matrixDocumentsClosed
	matrixDocumentsSpecRoot
	matrixDocumentsBrokenSpec
	matrixDocumentsHiddenDefinition
)

func matrixDocumentIssue(number int) string {
	return matrixDocuments + "-" + strconv.Itoa(number)
}

const (
	matrixEdited               = "edited.md"
	matrixRetired              = "retired.md"
	matrixRetiredDecision      = "decisions.md"
	matrixAttachment           = "attachment.txt"
	matrixApproved             = "approved.md"
	matrixApprovedByActor      = "approved-by-an-actor.md"
	matrixApprovedAtInputBound = "approved-at-input-bound.md"
	matrixWaiting              = "waiting.md"
	matrixPlan                 = "plan.md"
	matrixUntouched            = "untouched.md"
	matrixWritten              = "written.md"
	matrixMarked               = "marked.md"
	matrixClosedDocument       = "closed.md"
	matrixProjectDocument      = "project.md"
	matrixPrivateDocument      = "private.md"
)

func matrixDocumentOf(owner, name string) map[string]string {
	return map[string]string{"artifact": fmt.Sprintf(
		`select id::text from artifacts where coalesce(issue_key, project_key) = '%s' and slug = '%s'`, owner, model.ArtifactSlug(name))}
}

func matrixDocument(name string) map[string]string {
	return matrixDocumentOf(matrixDocumentIssue(matrixDocumentsOpen), name)
}

func matrixSpecOf(key string) map[string]string {
	return map[string]string{"artifact": fmt.Sprintf(`select id::text from artifacts where issue_key = '%s' and is_primary`, key)}
}

const matrixWaitingSummary = "The matrix's first summary of what the human approves."

var _ = registerCapabilityMatrixFamily(capabilityMatrixFamily{
	name:    "documents",
	private: matrixDocumentsPrivate,
	public:  matrixDocuments,
	options: func(*testing.T) testServerOptions {
		return testServerOptions{specRoots: matrixDocumentIssue(matrixDocumentsSpecRoot) + "," + matrixDocumentsPrivate + "-1"}
	},
	fill:  fillCapabilityMatrixDocuments,
	cases: capabilityMatrixDocumentsCases,
	apart: []string{"dispatch_request_approval", "dispatch_doc_edit"},
})

func TestCapabilityMatrixDocuments(t *testing.T) {
	t.Parallel()
	runCapabilityMatrix(t, "documents")
}

func TestCapabilityMatrixDocumentApprovalRequests(t *testing.T) {
	t.Parallel()
	runCapabilityMatrixApart(t, "documents", "dispatch_request_approval")
}

func TestCapabilityMatrixDocumentEdits(t *testing.T) {
	t.Parallel()
	runCapabilityMatrixApart(t, "documents", "dispatch_doc_edit")
}

func TestCapabilityFormFilteringPropagatesReadErrors(t *testing.T) {
	t.Parallel()
	_, database := newTestHandlerWithStore(t)
	issue := matrixDocumentIssue(matrixDocumentsBrokenSpec)
	form := specFormResult{documents: []specFormDocument{{
		artifact: model.Artifact{ID: capabilityMissingID, IssueKey: &issue, Name: "spec.md"},
		version:  1, specScope: specScope{scope: specScopeCovered},
		findings: []specFormFinding{{Document: "spec.md", ArtifactID: capabilityMissingID, Version: 1, Finding: specform.Finding{
			Node: "gale", Kind: specform.KindDefinition, Where: "spec.md version 1",
			Rule: "term-second-definition", Detail: "Another document already defines this term.", Issue: issue,
		}}},
	}}}
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx := withHeldViewer(t.Context(), model.Viewer{Restricted: true})
	if _, err := refusedSpecForm(ctx, tx, form, nil, specform.ActRequest); !errors.Is(err, pgx.ErrTxClosed) {
		t.Errorf("the approval request's failed filtering read returned %v, want pgx.ErrTxClosed", err)
	}
	if reason, breaks, err := specFormRestoreReason(ctx, tx, capabilityMissingID, form); !errors.Is(err, pgx.ErrTxClosed) || reason != "" || breaks {
		t.Errorf("the restoration's failed filtering read returned %q, %t, %v; want no reason, false, pgx.ErrTxClosed", reason, breaks, err)
	}
	if reason, breaks, err := specFormRestoreReason(ctx, database.Pool, capabilityMissingID, form); !errors.Is(err, pgx.ErrNoRows) || reason != "" || breaks {
		t.Errorf("the restoration's missing ask returned %q, %t, %v; want no reason, false, pgx.ErrNoRows", reason, breaks, err)
	}
}

func TestCapabilityApprovalRefusalWithholdsHiddenDefinition(t *testing.T) {
	t.Parallel()
	for _, reader := range []struct {
		class string
		sees  bool
	}{{"browser", true}, {"person-broker", false}, {"writing-personal", false}} {
		t.Run(reader.class, func(t *testing.T) {
			rig := newCapabilityMatrixRig(t, capabilityMatrixFixture(t), capabilityMatrixFamilies["documents"], reader.class)
			var artifactID string
			if err := rig.check.database.Pool.QueryRow(t.Context(), matrixSpecOf(matrixDocumentIssue(matrixDocumentsHiddenDefinition))["artifact"]).Scan(&artifactID); err != nil {
				t.Fatal(err)
			}
			targets := map[string]string{"artifact": artifactID}
			policy := map[string]any{"summary": "Approve this definition."}
			step := oneStep(t, "the approval request", rig.ask(t, rig.class, "dispatch_request_approval", targets, policy).answer)
			if step.Method != http.MethodPost || step.Route != "/api/v2/artifacts/{id}/approval-requests" ||
				step.Path != "/api/v2/artifacts/"+artifactID+"/approval-requests" ||
				step.Verdict != "denied" || step.Code != "SPEC_FORM" || step.Reason != "" {
				t.Fatalf("the approval request answered %+v, want its route denied SPEC_FORM", step)
			}
			call := rig.makeCall(t, rig.class, "dispatch_request_approval", callArguments(targets, policy), nil)
			requireStepAsCall(t, "the approval request", step, call, wantDenied("SPEC_FORM"))
			if call.status != http.StatusConflict {
				t.Fatalf("the approval request answered %d %s, want 409 SPEC_FORM", call.status, call.body)
			}
			var refusal specFormError
			if err := json.Unmarshal([]byte(call.body), &refusal); err != nil {
				t.Fatal(err)
			}
			root := matrixDocumentsPrivate + "-1"
			if refusal.FindingsTotal != 1 || len(refusal.Findings) != 1 {
				t.Fatalf("the approval request's findings are %+v, total %d; want one retained finding", refusal.Findings, refusal.FindingsTotal)
			}
			finding := refusal.Findings[0]
			if finding.Document != "spec.md" || finding.ArtifactID != artifactID || finding.Version != 1 ||
				finding.Node != "gale" || finding.Kind != specform.KindDefinition || finding.Rule != "term-second-definition" ||
				finding.Excerpt != "A light wind." {
				t.Errorf("the approval request's finding is %+v, want the requested document's second definition of gale", finding)
			}
			for _, hidden := range []string{root, "terms.md"} {
				if strings.Contains(step.Message, hidden) != reader.sees || strings.Contains(call.body, hidden) != reader.sees {
					t.Errorf("the approval request's step %+v and body %s name %q contrary to reader visibility %t", step, call.body, hidden, reader.sees)
				}
			}
		})
	}
}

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
		{matrixApprovedAtInputBound, "# Summary boundary\n\nThe summary reaches exactly 1,000 UTF-16 units.\n"},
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
	ids["the hidden terms"] = document("/api/v1/issues/"+private.Key, "terms.md", termsMd(termLine("gale", "A strong wind.")))
	hiddenDefinition := createdIssue(t, "file the spec under the private root", fill.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": matrixDocuments, "title": "Defines a term of the private root", "force": true, "parent": private.Key,
		"spec": specWithTerms(termLine("gale", "A light wind.")),
	}))
	if hiddenDefinition.Key != matrixDocumentIssue(matrixDocumentsHiddenDefinition) {
		return fmt.Errorf("filed %s, want %s", hiddenDefinition.Key, matrixDocumentIssue(matrixDocumentsHiddenDefinition))
	}
	ids["the spec under the private root"] = hiddenDefinition.PrimaryArtifactID
	settled := make([]string, 0, len(ids))
	for _, id := range ids {
		settled = append(settled, id)
	}
	awaitSettled(t, fill.database, settled...)
	requireTaken(t, "approve the hidden terms", fill.asPerson(t, http.MethodPost, "/api/v1/artifacts/"+ids["the hidden terms"]+"/reviews",
		map[string]any{"state": "approved"}), http.StatusCreated)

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

var matrixPersonScopeRequired = map[string]matrixWant{
	"project-scoped": wantDenied("OAUTH_SCOPE_REQUIRED"), "service-broker": wantDenied("OAUTH_SCOPE_REQUIRED"),
	"shared-agent": wantDenied("OAUTH_SCOPE_REQUIRED"), "service-token": wantDenied("OAUTH_SCOPE_REQUIRED"),
}

func matrixRemovalWant(want func(credentialClass) matrixWant) func(credentialClass) matrixWant {
	return func(class credentialClass) matrixWant {
		if refusal, refused := matrixPersonScopeRequired[class.name]; refused {
			return refusal
		}
		return want(class)
	}
}

func matrixPrivateDocumentWant(reader matrixWant) func(credentialClass) matrixWant {
	return matrixIssuesWant(wantTargetNotReadable(), map[string]matrixWant{"browser": reader, "project-scoped": wantDenied("PROJECT_SCOPE")})
}

var matrixEditOps = []any{map[string]any{"op": "insert", "after": "end", "markdown": "A paragraph the matrix adds."}}

var capabilityMatrixDocumentsCases = []capabilityMatrixCase{
	{tool: "dispatch_doc_edit", state: "anchored-in-the-live-document",
		lookup: matrixDocument(matrixEdited), policy: map[string]any{"ops": matrixEditOps},
		want: matrixIssuesWant(wantRuleAtCall("TARGET_NOT_FOUND"), nil)},
	{tool: "dispatch_doc_edit", state: "under-a-precondition",
		lookup: matrixDocument(matrixEdited), policy: map[string]any{"ops": matrixEditOps, "precondition": map[string]any{"document": "sha256:the-matrix-read-another"}},
		want: matrixIssuesWant(wantRuleAtCall("PRECONDITION_FAILED"), nil)},
	{tool: "dispatch_doc_edit", state: "precondition-naming-no-token",
		lookup: matrixDocument(matrixEdited), policy: map[string]any{"ops": matrixEditOps, "precondition": map[string]any{}},
		want: matrixIssuesWant(wantRuleAtCall("INVALID_PRECONDITION"), nil)},
	{tool: "dispatch_doc_edit", state: "precondition-naming-a-blank-token",
		lookup: matrixDocument(matrixEdited), policy: map[string]any{"ops": matrixEditOps, "precondition": map[string]any{"document": ""}},
		want: matrixIssuesWant(wantDenied("INVALID_PRECONDITION"), nil)},
	{tool: "dispatch_doc_edit", state: "precondition-naming-a-document-and-blocks",
		lookup: matrixDocument(matrixEdited), policy: map[string]any{"ops": matrixEditOps,
			"precondition": map[string]any{"document": matrixStaleToken, "blocks": []any{map[string]any{"id": "b1", "token": matrixStaleToken}}}},
		want: matrixIssuesWant(wantDenied("INVALID_PRECONDITION"), nil)},
	{tool: "dispatch_doc_edit", state: "precondition-naming-a-block-twice",
		lookup: matrixDocument(matrixEdited), policy: map[string]any{"ops": matrixEditOps,
			"precondition": map[string]any{"blocks": []any{map[string]any{"id": "b1", "token": matrixStaleToken}, map[string]any{"id": "b1", "token": matrixStaleToken}}}},
		want: matrixIssuesWant(wantDenied("INVALID_PRECONDITION"), nil)},
	{tool: "dispatch_doc_edit", state: "table-edit-under-a-precondition-naming-a-document-and-blocks",
		lookup: matrixDocument(matrixEdited), policy: map[string]any{"ops": []any{map[string]any{"op": "delete_row", "block": "matrix-no-such-table", "index": 99}},
			"precondition": map[string]any{"document": matrixStaleToken, "blocks": []any{map[string]any{"id": "b1", "token": matrixStaleToken}}}},
		want: matrixIssuesWant(matrixWant{verdict: "at-call", reason: "RULE_AT_CALL", code: "PRECONDITION_FAILED", callCode: "TARGET_NOT_FOUND"}, nil)},
	{tool: "dispatch_doc_edit", state: "replace-naming-no-with",
		lookup: matrixDocument(matrixEdited), policy: map[string]any{"ops": []any{map[string]any{"op": "replace", "find": "alpha"}}},
		withheld: map[string]any{"ops": matrixEditOps}, want: matrixIssuesWant(wantRuleAtCall("REPLACE_FIELDS"), nil)},
	{tool: "dispatch_doc_edit", state: "replace-carrying-markdown-for-with",
		lookup: matrixDocument(matrixEdited), policy: map[string]any{"ops": []any{map[string]any{"op": "replace", "find": "alpha", "markdown": "beta"}}},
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
	{tool: "dispatch_request_approval", state: "summary-at-the-input-bound",
		lookup: matrixDocument(matrixApprovedAtInputBound), policy: map[string]any{"summary": strings.Repeat("x", 998) + "\U0001F600"},
		want: matrixIssuesWant(wantAllowed(), nil)},
	{tool: "dispatch_request_approval", state: "summary-past-the-input-bound",
		lookup: matrixDocument(matrixApproved), policy: map[string]any{"summary": strings.Repeat("x", 999) + "\U0001F600"},
		want: matrixIssuesWant(wantDenied("CAP_EXCEEDED"), nil)},
	{tool: "dispatch_request_approval", state: "raw-summary-past-the-input-bound",
		lookup: matrixDocument(matrixApproved), policy: map[string]any{"summary": strings.Repeat("\r\n", 500) + "x"},
		want: matrixIssuesWant(wantDenied("CAP_EXCEEDED"), nil)},
	{tool: "dispatch_request_approval", state: "blank-summary-past-the-input-bound",
		lookup: matrixDocument(matrixApproved), policy: map[string]any{"summary": strings.Repeat(" ", 1001)},
		want: matrixIssuesWant(wantDenied("CAP_EXCEEDED"), nil)},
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
	{tool: "dispatch_request_approval", state: "waits-on-the-human-with-no-summary",
		lookup: matrixDocument(matrixWaiting), withheld: map[string]any{"summary": "Another summary of what the human approves."},
		want: matrixIssuesWant(wantRuleAtCall("APPROVAL_WAITS_ON_HUMAN"), nil)},
	{tool: "dispatch_request_approval", state: "breaks-the-form",
		lookup: matrixSpecOf(matrixDocumentIssue(matrixDocumentsBrokenSpec)), policy: map[string]any{"summary": "Approve a spec that breaks the form."},
		want: matrixIssuesWant(wantDenied("SPEC_FORM"), nil)},
	{tool: "dispatch_request_approval", state: "defines-a-hidden-term-again",
		lookup: matrixSpecOf(matrixDocumentIssue(matrixDocumentsHiddenDefinition)), policy: map[string]any{"summary": "Approve this definition."},
		want: matrixIssuesWant(wantDenied("SPEC_FORM"), nil)},
	{tool: "dispatch_request_approval", state: "actor-of-another-session",
		lookup: matrixDocument(matrixApprovedByActor), policy: map[string]any{"summary": "A session asks for this approval.", "actor": matrixOtherSession},
		added:      map[string]any{"actor": matrixOtherSession},
		want:       matrixIssuesWant(wantAllowed(), matrixProvingSession),
		restricted: new(wantTargetWritable())},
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

var matrixPrivateIssue = matrixDocumentsPrivate + "-1"

var matrixPrivateProjectDocument = matrixDocumentOf(matrixPrivateIssue, matrixPrivateDocument)

func matrixClosedIssueDocument(name string) map[string]string {
	return matrixDocumentOf(matrixDocumentIssue(matrixDocumentsClosed), name)
}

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
	"api.tokenlessPreconditionRefusal": {cases: []string{"dispatch_doc_edit/precondition-naming-no-token", "dispatch_doc_edit/precondition-naming-a-blank-token"}},
	"docs.ValidateEditPrecondition":    {cases: []string{"dispatch_doc_edit/precondition-naming-a-document-and-blocks", "dispatch_doc_edit/precondition-naming-a-block-twice"}},
	"api.sessionActorOf": {cases: []string{"dispatch_doc_edit/actor-of-another-session", "dispatch_request_approval/actor-of-another-session",
		"dispatch_plan_approve/actor-of-another-session", "dispatch_artifact_restore/actor-of-another-session"}},
	"api.approvedDocumentRefusal":         {cases: []string{"dispatch_request_approval/not-a-document"}},
	"api.server.approvalRequestDocuments": {cases: []string{"dispatch_request_approval/a-plan", "dispatch_request_approval/verification-beside-no-spec"}},
	"api.server.verificationDocumentFor":  {cases: []string{"dispatch_request_approval/spec-with-no-verification"}},
	"api.readApprovalRenewal":             {cases: []string{"dispatch_request_approval/waits-on-the-human", "dispatch_request_approval/waits-on-the-human-with-no-summary"}},
	"api.specFormResult.refusal":          {cases: []string{"dispatch_request_approval/breaks-the-form", "dispatch_request_approval/defines-a-hidden-term-again"}},
	"api.specFormRefusal.heldFrom":        {cases: []string{"dispatch_request_approval/breaks-the-form", "dispatch_request_approval/defines-a-hidden-term-again"}},
	"api.validateAskInputLength": {cases: []string{
		"dispatch_request_approval/summary-past-the-input-bound", "dispatch_request_approval/raw-summary-past-the-input-bound",
		"dispatch_request_approval/blank-summary-past-the-input-bound", "dispatch_request_approval/summary-past-the-bound",
	}},
	"api.approvalQuestion": {noInput: "approvalSummaryOf limits the raw summary to 1,000 UTF-16 units before approvalQuestion runs. " +
		"approvalRequestDocuments names at most two documents, each with a name bounded to 2,692 bytes by create and rename. " +
		"Their question and options cannot reach the 32,000-unit bound with an accepted summary"},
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
