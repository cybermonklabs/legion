package api

import (
	"bytes"
	"cmp"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// commandRequest is a request as packages/envoy-client's dispatch command sends it, written out by
// hand: a planner that built both the check's step and its call would make one mistake twice.
type commandRequest struct {
	method, path string
	body         map[string]any
	file         *commandFile
}

type commandFile struct {
	fields      map[string]string
	contentType string
	content     string
}

func (sent commandRequest) serve(t *testing.T, twin *brokerTokenRig, class credentialClass) callResult {
	t.Helper()
	body := any(sent.body)
	if actor := class.actor(); actor != nil && sent.file == nil {
		body = mergeMap(sent.body, map[string]any{"actor": actor})
	}
	if sent.file != nil {
		body = nil
	}
	request := class.request(t, sent.method, sent.path, body)
	if sent.file != nil {
		form, formType, err := apitest.MultipartUpload(sent.file.fields, sent.file.fields["name"], sent.file.contentType, []byte(sent.file.content))
		if err != nil {
			t.Fatal(err)
		}
		request.Body, request.ContentLength = io.NopCloser(bytes.NewReader(form.Bytes())), int64(form.Len())
		request.Header.Set("Content-Type", formType)
	}
	response := twin.serve(request)
	result := callResult{status: response.Code, body: response.Body.String(), method: sent.method, path: sent.path}
	if response.Code >= http.StatusBadRequest {
		result.code = gateRefusalOf(response).Code
	}
	return result
}

func TestACheckReadsEachFormOfAnArgumentAsTheCommandSendsIt(t *testing.T) {
	t.Parallel()
	rig, person := newHiddenPairRig(t, capabilityMatrixFixture(t), "person-broker")
	scoped, browser, reader := rig.class(t, "project-scoped"), rig.class(t, "browser"), rig.class(t, "read-only-broker")
	read := func(sql string) string {
		t.Helper()
		var id string
		if err := rig.check.database.Pool.QueryRow(t.Context(), sql).Scan(&id); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return id
	}
	commented, anchors := matrixCommentsIssue(matrixCommentedIssue), matrixCommentsIssue(matrixAnchorIssue)
	posted, uploaded := matrixMessagedKey(matrixMessagedIssue), matrixUpload(matrixUploadOverAFile)
	ask, anchored := read(matrixAskID), read(matrixAnchoredID)
	issueDocument, edited := read(matrixIssueDocumentID), read(matrixDocument(matrixEdited)["artifact"])
	message := matrixMessageID(matrixRootMessage)
	linked := matrixIssue(matrixLinkedElsewhere)
	const link = "https://github.com/acme/matrix/issues/701"
	notResolved := func(input string) matrixWant {
		return matrixWant{verdict: "at-call", reason: "INPUT_NOT_RESOLVED", input: input, status: http.StatusCreated}
	}
	created := func(want matrixWant) matrixWant {
		want.status = http.StatusCreated
		return want
	}
	for _, row := range []struct {
		name, command string
		class         credentialClass
		targets       map[string]string
		policy        map[string]any
		want          matrixWant
		gaps          []string
		// path is the step's where it is not that of the command's call.
		path string
		sent commandRequest
	}{
		{name: "an empty parent, repository and due date clear", command: "dispatch_issue_update", class: person,
			targets: map[string]string{"issue": capabilityOwnP0}, policy: map[string]any{"parent": "", "repo": "", "due_date": ""},
			want: wantAllowed(),
			sent: commandRequest{method: http.MethodPatch, path: "/api/v2/issues/" + capabilityOwnP0, body: map[string]any{"parent": nil, "repo": nil, "due_date": nil}}},

		{name: "a file over a file", command: "dispatch_artifact", class: person,
			targets: map[string]string{"issue": uploaded}, policy: map[string]any{"name": matrixUploadedFile, "path": "./" + matrixUploadedFile, "force": true},
			want: created(wantRuleAtCall("ARTIFACT_KIND_MISMATCH")), gaps: []string{"force"},
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + uploaded + "/artifacts",
				file: &commandFile{fields: map[string]string{"name": matrixUploadedFile}, contentType: "text/plain", content: "The next version of the file.\n"}}},
		{name: "a file under a new name", command: "dispatch_artifact", class: person,
			targets: map[string]string{"project": matrixUploads}, policy: map[string]any{"name": "matrix-new-file.txt", "path": "matrix-new-file.txt", "summary": "A first version."},
			want: created(wantRuleAtCall("REQUEST_TOO_LARGE")),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/projects/" + matrixUploads + "/artifacts",
				file: &commandFile{fields: map[string]string{"name": "matrix-new-file.txt", "summary": "A first version."}, contentType: "text/plain", content: "A new file.\n"}}},
		{name: "a file of an issue's plan", command: "dispatch_artifact", class: person,
			targets: map[string]string{"issue": matrixUpload(matrixUploadRoleName)}, policy: map[string]any{"name": "plan.md", "path": "plan.md"},
			want: created(wantRuleAtCall("ARTIFACT_ROLE_NAME")),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + matrixUpload(matrixUploadRoleName) + "/artifacts",
				file: &commandFile{fields: map[string]string{"name": "plan.md"}, contentType: "text/markdown", content: "# Plan\n\nThe first step.\n"}}},
		{name: "a file on a closed issue", command: "dispatch_artifact", class: person,
			targets: map[string]string{"issue": matrixUpload(matrixUploadClosed)}, policy: map[string]any{"name": "late.txt", "path": "late.txt"},
			want: wantDenied("ISSUE_CLOSED"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + matrixUpload(matrixUploadClosed) + "/artifacts",
				file: &commandFile{fields: map[string]string{"name": "late.txt"}, contentType: "text/plain", content: "Too late.\n"}}},
		{name: "a file under a deleted document's name", command: "dispatch_artifact", class: person,
			targets: map[string]string{"issue": matrixUpload(matrixUploadDeleted)}, policy: map[string]any{"name": matrixDeletedDocument, "path": matrixDeletedDocument},
			want: wantDenied("ARTIFACT_DELETED"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + matrixUpload(matrixUploadDeleted) + "/artifacts",
				file: &commandFile{fields: map[string]string{"name": matrixDeletedDocument}, contentType: "text/markdown", content: "# Back\n"}}},

		{name: "a comment by its link", command: "dispatch_edit_comment", class: scoped,
			targets: map[string]string{"comment": "dispatch://" + commented + "/comment/" + matrixBrokerSessionComment}, policy: map[string]any{"body": "Reworded by its link."},
			want: wantAllowed(),
			sent: commandRequest{method: http.MethodPatch, path: "/api/v2/comments/" + matrixBrokerSessionComment, body: map[string]any{"body": "Reworded by its link."}}},
		{name: "a comment of a document by its link", command: "dispatch_resolve_comment", class: scoped,
			targets: map[string]string{"comment": "dispatch://" + matrixComments + "/artifact/matrix-notes/comment/" + matrixDocumentComment},
			want:    wantAllowed(),
			sent:    commandRequest{method: http.MethodPut, path: "/api/v2/comments/" + matrixDocumentComment + "/state", body: map[string]any{"state": "resolved"}}},
		{name: "a comment by a link two comments answer to", command: "dispatch_edit_comment", class: person,
			targets: map[string]string{"comment": "dispatch://" + capabilityTitled + "/comment/" + capabilityCommentPrefix}, policy: map[string]any{"body": "Which one?"},
			want: wantDenied("ID_AMBIGUOUS"),
			sent: commandRequest{method: http.MethodPatch, path: "/api/v2/comments/" + capabilityCommentPrefix, body: map[string]any{"body": "Which one?"}}},
		{name: "a comment by a link whose short id a document's comment shares", command: "dispatch_resolve_comment", class: scoped,
			targets: map[string]string{"comment": "dispatch://" + commented + "/comment/" + matrixTwinPrefix},
			want:    wantAllowed(), path: "/api/v2/comments/" + matrixTwinPrefix + "/state",
			sent: commandRequest{method: http.MethodPut, path: "/api/v2/comments/" + matrixIssueTwin + "/state", body: map[string]any{"state": "resolved"}}},
		{name: "a document's comment by a link whose short id an issue's comment shares", command: "dispatch_resolve_comment", class: scoped,
			targets: map[string]string{"comment": "dispatch://" + matrixComments + "/artifact/matrix-notes/comment/" + matrixTwinPrefix},
			want:    wantAllowed(), path: "/api/v2/comments/" + matrixTwinPrefix + "/state",
			sent: commandRequest{method: http.MethodPut, path: "/api/v2/comments/" + matrixDocumentTwin + "/state", body: map[string]any{"state": "resolved"}}},
		{name: "an ask by a link with a short id", command: "dispatch_follow", class: scoped,
			targets: map[string]string{"ask": "dispatch://" + commented + "/ask/" + ask[:13]},
			want:    wantAllowed(), path: "/api/v2/asks/" + ask[:13] + "/followers/" + brokerTestSession,
			sent: commandRequest{method: http.MethodPut, path: "/api/v2/asks/" + ask + "/followers/" + brokerTestSession, body: map[string]any{}}},
		{name: "a reply to an id of zeros beside a GitHub reference", command: "dispatch_comment", class: person,
			targets: map[string]string{"issue": "acme/matrix#9"}, policy: map[string]any{"body": "To no comment.", "reply_to": "00000000-0000-0000-0000-000000000000"},
			want: wantDenied("INVALID_COMMENT"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + linked + "/comments",
				body: map[string]any{"body": "To no comment.", "reply_to": "00000000-0000-0000-0000-000000000000"}}},
		{name: "a quote of a document by its id as a URN", command: "dispatch_comment", class: person,
			targets: map[string]string{"issue": anchors}, policy: map[string]any{"body": "By a URN.", "artifact": "urn:uuid:" + strings.ToUpper(issueDocument), "quote": "Matrix anchors"},
			want: created(wantRuleAtCall("TARGET_NOT_FOUND")),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + anchors + "/comments",
				body: map[string]any{"body": "By a URN.", "anchor": map[string]any{"artifact": issueDocument, "quote": "Matrix anchors"}}}},
		{name: "an issue by its GitHub reference", command: "dispatch_issue_update", class: scoped,
			targets: map[string]string{"issue": "acme/matrix#9"}, policy: map[string]any{"title": "Renamed by its GitHub reference"},
			want: wantAllowed(),
			sent: commandRequest{method: http.MethodPatch, path: "/api/v2/issues/" + linked, body: map[string]any{"title": "Renamed by its GitHub reference"}}},

		{name: "a reply to a passage of a comment", command: "dispatch_comment", class: person,
			targets: map[string]string{"issue": anchors}, policy: map[string]any{"body": "On that passage.", "reply_to": "dispatch://" + anchors + "/comment/" + anchored + "#b-b1"},
			want: created(wantRuleAtCall("REQUEST_TOO_LARGE")),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + anchors + "/comments",
				body: map[string]any{"body": "On that passage.", "reply_to": anchored, "reply_to_block": "b1"}}},
		{name: "a reply to a passage the comment lacks", command: "dispatch_comment", class: person,
			targets: map[string]string{"issue": anchors}, policy: map[string]any{"body": "On no passage.", "reply_to": "dispatch://" + anchors + "/comment/" + anchored + "#b-b9"},
			want: wantDenied("INVALID_COMMENT"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + anchors + "/comments",
				body: map[string]any{"body": "On no passage.", "reply_to": anchored, "reply_to_block": "b9"}}},
		{name: "a reply to a part of an ask", command: "dispatch_comment", class: person,
			targets: map[string]string{"issue": commented}, policy: map[string]any{"body": "On that part.", "reply_to_ask": "dispatch://" + commented + "/ask/" + ask + "#b-b1"},
			want: wantAllowed(),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + commented + "/comments",
				body: map[string]any{"body": "On that part.", "ask_id": ask, "reply_to_block": "b1"}}},
		{name: "a reply to an ask by a short id", command: "dispatch_comment", class: person,
			targets: map[string]string{"issue": commented}, policy: map[string]any{"body": "By a short id.", "reply_to_ask": ask[:8]},
			want: notResolved("reply_to_ask"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + commented + "/comments",
				body: map[string]any{"body": "By a short id.", "ask_id": ask}}},
		{name: "a message in reply to a link", command: "dispatch_message", class: person,
			targets: map[string]string{"issue": posted}, policy: map[string]any{"body": "By its link.", "in_reply_to": "dispatch://" + posted + "/message/" + message},
			want: wantAllowed(),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + posted + "/messages",
				body: map[string]any{"body": "By its link.", "in_reply_to": message}}},
		{name: "a message in reply to a link that names no issue of its own", command: "dispatch_message", class: person,
			policy: map[string]any{"body": "On the session's issue.", "in_reply_to": "dispatch://" + posted + "/message/" + message},
			want:   notResolved("issue"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + posted + "/messages",
				body: map[string]any{"body": "On the session's issue.", "in_reply_to": message}}},
		{name: "a message in reply to a passage the message lacks", command: "dispatch_message", class: person,
			targets: map[string]string{"issue": posted}, policy: map[string]any{"body": "On no passage.", "in_reply_to": "dispatch://" + posted + "/message/" + message + "#b-b9"},
			want: wantDenied("INVALID_MESSAGE"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + posted + "/messages",
				body: map[string]any{"body": "On no passage.", "in_reply_to": message, "in_reply_to_block": "b9"}}},

		{name: "a quote of a document by its file name", command: "dispatch_comment", class: person,
			targets: map[string]string{"issue": anchors}, policy: map[string]any{"body": "On the heading.", "artifact": matrixAnchorDocumentName, "quote": "Matrix anchors"},
			want: created(wantRuleAtCall("TARGET_NOT_FOUND")),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + anchors + "/comments",
				body: map[string]any{"body": "On the heading.", "anchor": map[string]any{"artifact": issueDocument, "quote": "Matrix anchors"}}}},
		{name: "an ask about a quote of a document by its file name", command: "dispatch_ask", class: person,
			targets: map[string]string{"issue": anchors},
			policy:  map[string]any{"question": "Does the heading hold?", "anchor": map[string]any{"artifact": matrixAnchorDocumentName, "quote": "Matrix anchors"}},
			want:    created(wantRuleAtCall("TARGET_NOT_FOUND")),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + anchors + "/asks",
				body: map[string]any{"question": "Does the heading hold?", "anchor": map[string]any{"artifact": issueDocument, "quote": "Matrix anchors"}}}},
		{name: "a comment on a project document by its file name", command: "dispatch_comment", class: scoped,
			targets: map[string]string{"project": matrixComments, "artifact": matrixProjectDocumentName}, policy: map[string]any{"body": "On the document."},
			want: wantAllowed(),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/artifacts/" + read(matrixProjectDocumentID) + "/comments", body: map[string]any{"body": "On the document."}}},
		{name: "a document edit by a name with no owner", command: "dispatch_doc_edit", class: scoped,
			targets: map[string]string{"artifact": matrixEdited}, policy: map[string]any{"ops": matrixEditOps},
			want: matrixWant{verdict: "at-call", reason: "INPUT_NOT_RESOLVED", input: "artifact", status: http.StatusOK},
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/artifacts/" + edited + "/edits", body: map[string]any{"ops": matrixEditOps}}},
		{name: "a document edit by a name with no owner, by a reader", command: "dispatch_doc_edit", class: reader,
			targets: map[string]string{"artifact": matrixEdited}, policy: map[string]any{"ops": matrixEditOps},
			want: wantDenied("READ_ONLY_TOKEN"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/artifacts/" + edited + "/edits", body: map[string]any{"ops": matrixEditOps}}},
		{name: "a document edit whose document is in ref", command: "dispatch_doc_edit", class: person,
			targets: map[string]string{"issue": matrixDocumentIssue(matrixDocumentsOpen)},
			policy:  map[string]any{"ops": matrixEditOps, "ref": "dispatch://" + matrixDocumentIssue(matrixDocumentsOpen) + "/artifact/edited-md"},
			want:    matrixWant{verdict: "at-call", reason: "INPUT_NOT_RESOLVED", input: "ref", status: http.StatusOK},
			sent:    commandRequest{method: http.MethodPost, path: "/api/v2/artifacts/" + edited + "/edits", body: map[string]any{"ops": matrixEditOps}}},
		{name: "a comment whose owner is in ref", command: "dispatch_comment", class: person,
			targets: map[string]string{"artifact": issueDocument},
			policy:  map[string]any{"body": "By ref.", "quote": "Matrix anchors", "ref": "dispatch://" + anchors + "/artifact/matrix-anchors"},
			want:    notResolved("ref"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + anchors + "/comments",
				body: map[string]any{"body": "By ref.", "anchor": map[string]any{"artifact": issueDocument, "quote": "Matrix anchors"}}}},
		{name: "a comment on an issue's document that names no issue", command: "dispatch_comment", class: person,
			targets: map[string]string{"artifact": issueDocument}, policy: map[string]any{"body": "By the session's issue.", "quote": "Matrix anchors"},
			want: notResolved("issue"), path: "/api/v2/artifacts/" + issueDocument + "/comments",
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + anchors + "/comments",
				body: map[string]any{"body": "By the session's issue.", "anchor": map[string]any{"artifact": issueDocument, "quote": "Matrix anchors"}}}},
		{name: "an upload that names no owner", command: "dispatch_artifact", class: person,
			policy: map[string]any{"name": "matrix-unowned.md", "content": "# Unowned\n"},
			want:   notResolved("issue"),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + matrixUpload(matrixUploadEmpty) + "/artifacts",
				body: map[string]any{"name": "matrix-unowned.md", "content": "# Unowned\n"}}},

		{name: "a comment's mentions", command: "dispatch_comment", class: person,
			targets: map[string]string{"issue": commented}, policy: map[string]any{"body": "To a session.", "mentions": []any{"session:" + matrixRecipient}},
			want: wantAllowed(),
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + commented + "/comments",
				body: map[string]any{"body": "To a session.", "mentions": []any{map[string]any{"target": "session:" + matrixRecipient}}}}},
		{name: "an issue's new link", command: "dispatch_issue_update", class: person,
			targets: map[string]string{"issue": capabilityTitled}, policy: map[string]any{"external_links": []any{link, link}},
			want: wantAllowed(),
			sent: commandRequest{method: http.MethodPatch, path: "/api/v2/issues/" + capabilityTitled, body: map[string]any{"external_links": []any{map[string]any{"url": link}}}}},
		{name: "a link another issue holds", command: "dispatch_issue_update", class: person,
			targets: map[string]string{"issue": capabilityPriorityTwo}, policy: map[string]any{"external_links": []any{"https://github.com/Acme/Matrix/pull/9"}, "status": "done"},
			want: wantDenied("EXTERNAL_LINK_TAKEN"),
			sent: commandRequest{method: http.MethodPatch, path: "/api/v2/issues/" + capabilityPriorityTwo,
				body: map[string]any{"external_links": []any{map[string]any{"url": "https://github.com/Acme/Matrix/pull/9"}}, "status": "done"}}},
		{name: "a close beside a new link", command: "dispatch_issue_update", class: person,
			targets: map[string]string{"issue": capabilityKeyedPriority}, policy: map[string]any{"external_links": []any{link + "2"}, "status": "done"},
			want: matrixWant{verdict: "at-call", reason: "INPUT_NOT_RESOLVED", input: "external_links", status: http.StatusOK},
			sent: commandRequest{method: http.MethodPatch, path: "/api/v2/issues/" + capabilityKeyedPriority,
				body: map[string]any{"external_links": []any{map[string]any{"url": link + "2"}}, "status": "done"}}},
		{name: "an issue's links taken away", command: "dispatch_issue_update", class: browser,
			targets: map[string]string{"issue": capabilityControlled}, policy: map[string]any{"external_links": []any{}},
			want: wantAllowed(),
			sent: commandRequest{method: http.MethodPatch, path: "/api/v2/issues/" + capabilityControlled, body: map[string]any{"external_links": []any{}}}},
		{name: "a result's role", command: "dispatch_result", class: person,
			targets: map[string]string{"issue": matrixUnlinked(matrixUnlinkedChecks)},
			policy:  map[string]any{"check": matrixUnlinkedCheck, "commit": headCommit, "verdict": "fail", "role": "No Role Of This Shape"},
			want:    wantAllowed(), gaps: []string{"role"},
			sent: commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + matrixUnlinked(matrixUnlinkedChecks) + "/results",
				body: map[string]any{"check": matrixUnlinkedCheck, "commit": headCommit, "verdict": "fail"}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer := rig.ask(t, row.class, row.command, row.targets, row.policy).answer
			step := oneStep(t, row.name, answer)
			var gaps []string
			for _, gap := range answer.Gaps {
				gaps = append(gaps, gap.Reason+" "+gap.Input)
			}
			want := make([]string, len(row.gaps))
			for index, input := range row.gaps {
				want[index] = "INPUT_NOT_DECLARED " + input
			}
			if strings.Join(gaps, ", ") != strings.Join(want, ", ") {
				t.Errorf("the check names the gaps %v, want %v", gaps, want)
			}
			call := row.sent.serve(t, rig.call, row.class)
			if step.Verdict != row.want.verdict || step.Reason != row.want.reason || step.Code != row.want.code || step.Input != row.want.input {
				t.Fatalf("the check answered %+v, want %s; the command's call answered %d %s", step, row.want, call.status, call.body)
			}
			if path := cmp.Or(row.path, call.path); step.Path != "" && step.Path != path {
				t.Errorf("the step names %s, want %s", step.Path, path)
			}
			requireStepAsCall(t, row.name, step, call, row.want)
		})
	}
}

// documentForms are the ways a call names one document, its id first.
type documentForms struct {
	name    string
	command string
	owner   map[string]string
	id      string
	named   map[string]string
	policy  map[string]any
}

// A kind that the check does not judge would leave an upload denied that its call may store.
func TestAFileUploadIsJudgedAsEachKindThatIsStored(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	var constraint string
	if err := database.Pool.QueryRow(t.Context(), `select pg_get_constraintdef(oid) from pg_constraint
		where conrelid = 'public.artifacts'::regclass and conname = 'artifacts_kind_check'`).Scan(&constraint); err != nil {
		t.Fatalf("read the kinds an artifact may have: %v", err)
	}
	var stored, judged []string
	for _, kind := range regexp.MustCompile(`'(\w+)'`).FindAllStringSubmatch(constraint, -1) {
		stored = append(stored, kind[1])
	}
	for _, file := range oneFileOfEachKind {
		kind, _ := artifactKind(file.ContentType, file.ContentType, file.Content)
		judged = append(judged, kind)
	}
	slices.Sort(stored)
	slices.Sort(judged)
	if !slices.Equal(judged, stored) {
		t.Errorf("the check judges a file as each of %v, and an artifact's kind is one of %v (%s)", judged, stored, constraint)
	}
}

func TestADocumentByItsNameGetsTheVerdictOfItsID(t *testing.T) {
	t.Parallel()
	rig, person := newHiddenPairRig(t, capabilityMatrixFixture(t), "person-broker")
	read := func(sql string) string {
		t.Helper()
		var id string
		if err := rig.check.database.Pool.QueryRow(t.Context(), sql).Scan(&id); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return id
	}
	open, closed := matrixDocumentIssue(matrixDocumentsOpen), matrixDocumentIssue(matrixDocumentsClosed)
	broken, deletedOn := matrixDocumentIssue(matrixDocumentsBrokenSpec), matrixUpload(matrixUploadDeleted)
	named := func(slug, file string) map[string]string { return map[string]string{"slug": slug, "file name": file} }
	for _, forms := range []documentForms{
		{name: "an edit of a closed issue's document", command: "dispatch_doc_edit", owner: map[string]string{"issue": closed},
			id: read(matrixDocumentOf(closed, matrixClosedDocument)["artifact"]), named: named("closed-md", matrixClosedDocument), policy: map[string]any{"ops": matrixEditOps}},
		{name: "an edit of a closed issue's spec", command: "dispatch_doc_edit", owner: map[string]string{"issue": closed},
			id: read(matrixSpecOf(closed)["artifact"]), named: map[string]string{"slug": "spec", "default": ""}, policy: map[string]any{"ops": matrixEditOps}},
		{name: "a comment on a project's document", command: "dispatch_comment", owner: map[string]string{"project": matrixComments},
			id: read(matrixProjectDocumentID), named: named("matrix-notes", matrixProjectDocumentName), policy: map[string]any{"body": "By any name."}},
		{name: "an ask about a project's document", command: "dispatch_ask", owner: map[string]string{"project": matrixAsks},
			id: read(matrixAskedArtifact(matrixAskedDocument)["artifact"]), named: named("matrix-asked-md", matrixAskedDocument), policy: map[string]any{"question": "By which name?"}},
		{name: "an approval request of an issue's document", command: "dispatch_request_approval", owner: map[string]string{"issue": open},
			id: read(matrixDocument(matrixEdited)["artifact"]), named: named("edited-md", matrixEdited)},
		{name: "an approval request of a spec that breaks the form", command: "dispatch_request_approval", owner: map[string]string{"issue": broken},
			id: read(matrixSpecOf(broken)["artifact"]), named: map[string]string{"slug": "spec", "default": ""}},
		{name: "a plan's review", command: "dispatch_plan_approve", owner: map[string]string{"issue": open},
			id: read(matrixDocument(matrixPlan)["artifact"]), named: map[string]string{"slug": "plan-md", "file name": matrixPlan, "default": ""}, policy: map[string]any{"version": 1}},
		{name: "a deletion of an issue's document", command: "dispatch_artifact_delete", owner: map[string]string{"issue": open},
			id: read(matrixDocument(matrixUntouched)["artifact"]), named: named("untouched-md", matrixUntouched)},
		{name: "a restore of an issue's document", command: "dispatch_artifact_restore", owner: map[string]string{"issue": deletedOn},
			id: read(matrixDocumentOf(deletedOn, matrixDeletedDocument)["artifact"]), named: named("deleted-notes-md", matrixDeletedDocument)},
	} {
		t.Run(forms.name, func(t *testing.T) {
			targets := func(document string) map[string]string {
				named := map[string]string{}
				for name, owner := range forms.owner {
					named[name] = owner
				}
				if document != "" {
					named["artifact"] = document
				}
				return named
			}
			for _, class := range append(rig.classes, person) {
				byID := oneStep(t, class.name+" by id", rig.ask(t, class, forms.command, targets(forms.id), forms.policy).answer)
				if class.name == "person-broker" && byID.Verdict == "at-call" {
					t.Fatalf("the verdict by id is %+v, and two at-call answers prove no equal verdict", byID)
				}
				for form, name := range forms.named {
					byName := oneStep(t, class.name+" by "+form, rig.ask(t, class, forms.command, targets(name), forms.policy).answer)
					if byName.Path == "" && byName.Verdict == "denied" {
						byName.Path = byID.Path
					}
					if byName != byID {
						t.Errorf("%s by its %s %q answered %+v, and by its id %+v", class.name, form, name, byName, byID)
					}
				}
			}
		})
	}
}

func TestALimitedTokenLearnsNothingOfANamedDocument(t *testing.T) {
	t.Parallel()
	rig, _ := newHiddenPairRig(t, capabilityMatrixFixture(t), "person-broker")
	classes := []credentialClass{deployCapabilityCaller(t, rig), rig.class(t, "results-only"), rig.class(t, "read-only-broker"), rig.class(t, "read-only-personal")}
	for _, class := range classes {
		answers := map[string]string{}
		for _, name := range []string{matrixEdited, "edited-md", "no-such-document", ""} {
			targets := map[string]string{"issue": matrixDocumentIssue(matrixDocumentsOpen), "artifact": name}
			if name == "" {
				delete(targets, "artifact")
			}
			answered := rig.ask(t, class, "dispatch_doc_edit", targets, map[string]any{"ops": matrixEditOps})
			if step := oneStep(t, class.name, answered.answer); step.Verdict != "denied" || step.Path != "" {
				t.Errorf("%s about %q answered %+v, want a denied step with no path", class.name, name, step)
			}
			answers[answered.response.Body.String()] = name
		}
		if len(answers) != 1 {
			t.Errorf("%s got %d different answers about documents that exist and one that does not: %v", class.name, len(answers), answers)
		}
	}
}

const (
	hiddenDocumentSlug  = "hidden-notes-md"
	hiddenDocumentName  = "Hidden notes.md"
	hiddenDocumentTwice = "Twice named.md"
)

func seedHiddenDocuments(t *testing.T, twin *brokerTokenRig) {
	t.Helper()
	for _, owner := range []any{capabilityPrivateIssue, nil} {
		for slug, name := range map[string]string{hiddenDocumentSlug: hiddenDocumentName, "twice-named-md": hiddenDocumentTwice, "twice-named-md-2": hiddenDocumentTwice} {
			seedExec(t, twin.database, "store the private document "+slug,
				`insert into artifacts (issue_key, project_key, slug, name, kind, created_by) values ($1, $2, $3, $4, 'doc', $5::jsonb)`,
				owner, privateTestProject, slug, name, idPrefixAuthor)
		}
	}
}

// requireHiddenOwnersAnsweredAsMissing asks about documents by name on an owner that the caller may
// not read and on one that does not exist, and wants one answer, byte for byte but for the owner.
func requireHiddenOwnersAnsweredAsMissing(t *testing.T, rig capabilityRig, class credentialClass) {
	t.Helper()
	anchor := func(name string) map[string]any { return map[string]any{"artifact": name, "quote": "A passage"} }
	for _, tool := range []struct {
		command string
		policy  map[string]any
		byPath  bool
		owners  []string
	}{
		{command: "dispatch_doc_edit", policy: map[string]any{"ops": matrixEditOps}, byPath: true, owners: []string{"issue", "project"}},
		{command: "dispatch_request_approval", byPath: true, owners: []string{"issue", "project"}},
		{command: "dispatch_plan_approve", policy: map[string]any{"version": 1}, byPath: true, owners: []string{"issue"}},
		{command: "dispatch_artifact_delete", byPath: true, owners: []string{"issue", "project"}},
		{command: "dispatch_artifact_restore", byPath: true, owners: []string{"issue", "project"}},
		{command: "dispatch_comment", policy: map[string]any{"body": "On a passage.", "quote": "A passage"}, owners: []string{"issue", "project"}},
		{command: "dispatch_ask", policy: map[string]any{"question": "Does the passage hold?"}, owners: []string{"issue", "project"}},
		{command: "dispatch_suggest", policy: map[string]any{"quote": "A passage", "replace_with": "Another"}, owners: []string{"issue", "project"}},
	} {
		for _, owner := range tool.owners {
			hidden, missing, readable := capabilityPrivateIssue, missingIssue, capabilityTitled
			if owner == "project" {
				hidden, missing, readable = privateTestProject, missingProject, brokerTestProject
			}
			ask := func(key, name string) string {
				targets, policy := map[string]string{owner: key}, mergeMap(tool.policy, nil)
				if tool.command == "dispatch_ask" && owner == "issue" && name != "" {
					policy["anchor"] = anchor(name)
				} else if name != "" {
					targets["artifact"] = name
				}
				return strings.ReplaceAll(rig.ask(t, class, tool.command, targets, policy).response.Body.String(), key, "<owner>")
			}
			answers := map[string]string{}
			for _, name := range []string{hiddenDocumentSlug, hiddenDocumentName, hiddenDocumentTwice, "no-such-document", ""} {
				what := class.name + ": " + tool.command + " by " + owner + " and " + name
				answer := ask(hidden, name)
				if other := ask(missing, name); answer != other {
					t.Errorf("%s: a hidden owner answers %s, and a missing one %s", what, answer, other)
				}
				if name != "" {
					answers[answer] = name
				}
			}
			if len(answers) != 1 {
				t.Errorf("%s: %s by %s answers %d ways about the names of one hidden owner: %v", class.name, tool.command, owner, len(answers), answers)
			}
			if answer := ask(readable, "no-such-document"); tool.byPath && answers[answer] == "" {
				t.Errorf("%s: %s by %s answers %s for a name that a readable owner lacks, and %v for a hidden owner", class.name, tool.command, owner, answer, answers)
			}
		}
	}
}

func requireNoStandIn(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	if standInPattern.MatchString(response.Body.String()) {
		t.Errorf("the check's answer holds a stand-in id: %s", response.Body)
	}
}

var standInPattern = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-8[0-9a-f]{3}-[0-9a-f]{4}-[0-9a-f]{12}`)

func withKnownIDs(step plannedStep) plannedStep {
	for _, held := range step.call.standIns {
		if held.names != nil && held.names.document != "" {
			encoded, _ := json.Marshal(held.names.document)
			step.path = strings.ReplaceAll(step.path, held.id, held.names.document)
			step.body = bytes.ReplaceAll(step.body, []byte(`"`+held.id+`"`), encoded)
		}
	}
	return step
}
