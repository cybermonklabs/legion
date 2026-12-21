package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

// matrixComments is the comments family's project, public, whose issues it files in the order of
// their constants below.
const matrixComments = "MXCOM"

const (
	matrixCommentedIssue = iota + 1
	matrixClosedCommentIssue
	matrixAnchorIssue
)

// matrixCommentsIssue is the key of the issue numbered number in matrixComments.
func matrixCommentsIssue(number int) string {
	return matrixComments + "-" + strconv.Itoa(number)
}

// The comments the comments family's fill writes under ids of its own: on matrixCommentedIssue
// one by brokerTestPerson, one by the session the broker-issued tokens prove, one by the session
// the classes that prove none name (capabilityActingSession), one by a session no class proves, one
// its author deleted and two open ones; on matrixClosedCommentIssue one brokerTestPerson resolved
// before the issue closed; on the project document one with no anchor; and, by brokerTestPerson
// with an anchor the fill writes as its own text, on matrixAnchorIssue one whose anchor names a
// document no row holds, a resolved root whose anchor names that document too, and a resolved root
// whose anchor names matrixAnchorIssue's document, and on the project document a resolved root
// whose anchor names the project document and one whose anchor names the document no row holds.
const (
	matrixPersonsComment       = "c0aa0000-0000-4000-8000-000000000001"
	matrixBrokerSessionComment = "c0aa0000-0000-4000-8000-000000000002"
	matrixActingSessionComment = "c0aa0000-0000-4000-8000-000000000003"
	matrixOtherSessionComment  = "c0aa0000-0000-4000-8000-000000000004"
	matrixDeletedComment       = "c0aa0000-0000-4000-8000-000000000005"
	matrixOpenComment          = "c0aa0000-0000-4000-8000-000000000006"
	matrixOpenCommentForActor  = "c0aa0000-0000-4000-8000-000000000007"
	matrixResolvedOnClosed     = "c0aa0000-0000-4000-8000-000000000008"
	matrixDocumentComment      = "c0aa0000-0000-4000-8000-000000000009"
	matrixGoneAnchorComment    = "c0aa0000-0000-4000-8000-00000000000a"
	matrixGoneAnchorRoot       = "c0aa0000-0000-4000-8000-00000000000b"
	matrixResolvedAnchoredRoot = "c0aa0000-0000-4000-8000-00000000000c"
	matrixDocumentAnchoredRoot = "c0aa0000-0000-4000-8000-00000000000d"
	matrixDocumentGoneRoot     = "c0aa0000-0000-4000-8000-00000000000e"
)

// The text of matrixAnchorIssue's document, whose sentences the fill's anchors quote, one each.
const (
	matrixAnchoredQuote  = "The first sentence the matrix anchors a comment to."
	matrixPendingQuote   = "The second sentence a pending suggestion replaces."
	matrixAcceptedQuote  = "The third sentence an accepted suggestion replaced."
	matrixAnchorDocument = "# Matrix anchors\n\n" + matrixAnchoredQuote + "\n\n" + matrixPendingQuote + "\n\n" + matrixAcceptedQuote + "\n"
)

// The words the fill writes into the rows it makes through the document and comment routes, which
// the statements below find them by.
const (
	matrixProjectDocumentName = "Matrix notes"
	matrixDeletedDocumentName = "Matrix notes deleted"
	matrixAnchorDocumentName  = "Matrix anchors"
	matrixDeletedAnchorsName  = "Matrix anchors deleted"
	matrixAskQuestion         = "Which sentence should the matrix keep?"
	matrixAnchoredBody        = "A comment anchored to the first sentence."
	matrixPendingReplacement  = "The second sentence as the suggestion writes it."
	matrixAcceptedReplacement = "The third sentence as the accepted suggestion wrote it."
)

// The statements that read the ids the document and comment routes drew for the rows the fill
// makes through them (capabilityMatrixCase.lookup): a document's id is its route's, and an
// anchor's mark is the document's own, so the fill could write none of them under an id of its
// choosing. They find the project document, matrixAnchorIssue's document and one of its documents
// an earlier build's delete marked, a project document so marked, and on matrixAnchorIssue's
// document a comment anchored to a quote, a pending suggestion, and a suggestion brokerTestPerson
// accepted; and the asks of matrixCommentedIssue and of capabilityPrivateIssue.
const (
	matrixProjectDocumentID = `select id::text from artifacts where project_key = '` + matrixComments +
		`' and issue_key is null and name = '` + matrixProjectDocumentName + `'`
	matrixDeletedDocumentID = `select id::text from artifacts where project_key = '` + matrixComments +
		`' and issue_key is null and name = '` + matrixDeletedDocumentName + `'`
	matrixIssueDocumentID  = `select id::text from artifacts where issue_key = '` + matrixComments + `-3' and name = '` + matrixAnchorDocumentName + `'`
	matrixAnchoredID       = `select id::text from comments where issue_key = '` + matrixComments + `-3' and body = '` + matrixAnchoredBody + `'`
	matrixPendingID        = `select id::text from comments where suggestion->>'replace_with' = '` + matrixPendingReplacement + `'`
	matrixAcceptedID       = `select id::text from comments where suggestion->>'replace_with' = '` + matrixAcceptedReplacement + `'`
	matrixDeletedAnchorsID = `select id::text from artifacts where issue_key = '` + matrixComments + `-3' and name = '` + matrixDeletedAnchorsName + `'`
	matrixAskID            = `select id::text from asks where issue_key = '` + matrixComments + `-1' and question = '` + matrixAskQuestion + `'`
	matrixPrivateAskID     = `select id::text from asks where issue_key = '` + capabilityPrivateIssue + `'`
)

var _ = registerCapabilityMatrixFamily(capabilityMatrixFamily{
	name:    "comments",
	private: privateTestProject,
	public:  matrixComments,
	fill:    fillCapabilityMatrixComments,
	cases:   capabilityMatrixCommentsCases,
})

func TestCapabilityMatrixComments(t *testing.T) {
	t.Parallel()
	runCapabilityMatrix(t, "comments")
	t.Run("a-session-mention-asks-no-listener", func(t *testing.T) {
		listener, heard := newMentionListener(t)
		issuer := newServiceTokenIssuer(t)
		check, call := capabilityTwins(t, capabilityMatrixFixture(t), testServerOptions{oidc: issuer.verifier(t), envoyURL: listener.URL})
		cut := asof.CutAt(databaseClock(t, check.database).Add(-time.Hour))
		rig := capabilityRig{check: check, call: call, classes: credentialClasses(t, issuer, cut, check, call)}
		writer := rig.class(t, "person-broker")
		targets := map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}
		policy := map[string]any{"body": "[planner](dispatch://agent/s1) please look."}
		step := oneStep(t, "a comment that mentions a session", rig.ask(t, writer, "dispatch_comment", targets, policy).answer)
		if _, answered := heard.lookupCounts(); answered != 0 {
			t.Errorf("the check of a comment that mentions a session made %d listener lookups, want none", answered)
		}
		if step.Verdict != "allowed" {
			t.Errorf("a comment that mentions a session answered %+v, want allowed", step)
		}
		requirePairedWithCall(t, "a comment that mentions a session", step, rig.makeCall(t, writer, "dispatch_comment", callArguments(targets, policy), nil))
		if _, answered := heard.lookupCounts(); answered == 0 {
			t.Errorf("the call of a comment that mentions a session made no listener lookup, so the stub is not the listener the write asks")
		}
	})
}

// TestAReplyIsJudgedOnItsNamedOwner holds a reply's check to the owner the call names, never the
// one its reply_to's comment belongs to: a reply naming a comment of a private project's issue and
// one naming a comment no row holds answer alike wherever they are asked, so no answer tells a
// project-scoped caller that the private comment exists.
func TestAReplyIsJudgedOnItsNamedOwner(t *testing.T) {
	t.Parallel()
	matrix := newCapabilityMatrixRig(t, capabilityMatrixFixture(t), capabilityMatrixFamilies["comments"], "project-scoped")
	rig, scoped := matrix.capabilityRig, matrix.class
	replies := []string{capabilityPrivateComment, capabilityMissingID}
	body := map[string]any{"body": "A reply the client writes only into its call."}

	t.Run("on an issue the caller writes", func(t *testing.T) {
		var steps []capabilityStepForTest
		for _, replyTo := range replies {
			targets, policy := map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, map[string]any{"reply_to": replyTo}
			step := oneStep(t, "a reply to "+replyTo, rig.ask(t, scoped, "dispatch_comment", targets, policy).answer)
			arguments := callArguments(targets, policy)
			arguments["body"] = body["body"]
			call := rig.makeCall(t, scoped, "dispatch_comment", arguments, nil)
			var refusal refusalAnswer
			_ = json.Unmarshal([]byte(call.body), &refusal)
			if step.Method != http.MethodPost || step.Route != "/api/v2/issues/{key}/comments" || step.Verdict != "denied" || step.Code != "INVALID_COMMENT" ||
				call.status != http.StatusBadRequest || call.code != "INVALID_COMMENT" || step.Message != refusal.Error {
				t.Errorf("a reply to %s answered %+v and its call %d %s, want POST /api/v2/issues/{key}/comments denied as the call's 400 INVALID_COMMENT", replyTo, step, call.status, call.body)
			}
			steps = append(steps, step)
		}
		if steps[0] != steps[1] {
			t.Errorf("the reply to the private comment answered %+v and the reply to a missing one %+v, want the same", steps[0], steps[1])
		}
	})

	t.Run("naming only reply_to", func(t *testing.T) {
		var answers []string
		for _, replyTo := range replies {
			trace := &capabilityTrace{}
			request := scoped.request(t, http.MethodPost, capabilityChecksPath, capabilityRequest(scoped, "dispatch_comment", nil, map[string]any{"reply_to": replyTo}))
			response := rig.check.serve(request.WithContext(context.WithValue(request.Context(), capabilityTraceKey{}, trace)))
			if response.Code != http.StatusOK {
				t.Fatalf("the check of a reply naming only %s answered %d %s, want 200", replyTo, response.Code, response.Body)
			}
			answer := decodeBody[capabilityAnswerForTest](t, response)
			if len(answer.Steps) != 0 || len(answer.Gaps) != 1 || answer.Gaps[0].Reason != "ROUTE_NOT_CHOSEN" {
				t.Errorf("a reply naming only %s answered %+v, want one ROUTE_NOT_CHOSEN gap and no step", replyTo, answer)
			}
			for _, statement := range trace.read() {
				if strings.Contains(strings.ToLower(statement.sql), "comments") {
					t.Errorf("the check of a reply naming only %s read the comments: %q", replyTo, statement.sql)
				}
			}
			answers = append(answers, response.Body.String())
		}
		if answers[0] != answers[1] {
			t.Errorf("the reply naming only the private comment answered %s and the one naming a missing comment %s, want the same bytes", answers[0], answers[1])
		}
		for _, told := range []string{capabilityPrivateIssue, privateTestProject, "Private work"} {
			if strings.Contains(answers[0], told) {
				t.Errorf("the answer about a reply naming only the private comment tells %q: %s", told, answers[0])
			}
		}
	})

	t.Run("on the private project's issue", func(t *testing.T) {
		var steps []capabilityStepForTest
		for _, replyTo := range replies {
			targets, policy := map[string]string{"issue": capabilityPrivateIssue}, map[string]any{"reply_to": replyTo}
			step := oneStep(t, "a reply to "+replyTo+" on the private issue", rig.ask(t, scoped, "dispatch_comment", targets, policy).answer)
			arguments := callArguments(targets, policy)
			arguments["body"] = body["body"]
			call := rig.makeCall(t, scoped, "dispatch_comment", arguments, nil)
			var refusal refusalAnswer
			_ = json.Unmarshal([]byte(call.body), &refusal)
			if step.Verdict != "denied" || step.Code != "PROJECT_SCOPE" || call.status != http.StatusForbidden || call.code != "PROJECT_SCOPE" || step.Message != refusal.Error {
				t.Errorf("a reply to %s on the private issue answered %+v and its call %d %s, want both 403 PROJECT_SCOPE with the call's message", replyTo, step, call.status, call.body)
			}
			steps = append(steps, step)
		}
		if steps[0] != steps[1] {
			t.Errorf("on the private issue the reply to its comment answered %+v and the reply to a missing one %+v, want the same", steps[0], steps[1])
		}
	})

	t.Run("routes", func(t *testing.T) {
		writer := rig.class(t, "person-broker")
		var document string
		if err := rig.check.database.Pool.QueryRow(t.Context(), matrixProjectDocumentID).Scan(&document); err != nil {
			t.Fatalf("read the project document's id: %v", err)
		}
		for _, row := range []struct {
			what, route, target string
			targets             map[string]string
			replyTo             string
		}{
			{"a reply on the project document", "/api/v2/artifacts/{id}/comments", document,
				map[string]string{"artifact": document}, matrixDocumentComment},
			{"a reply on an issue", "/api/v2/issues/{key}/comments", matrixCommentsIssue(matrixCommentedIssue),
				map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, matrixPersonsComment},
		} {
			policy := map[string]any{"reply_to": row.replyTo}
			step := oneStep(t, row.what, rig.ask(t, writer, "dispatch_comment", row.targets, policy).answer)
			if step.Method != http.MethodPost || step.Route != row.route || !strings.Contains(step.Path, row.target) || step.Verdict != "allowed" {
				t.Errorf("%s answered %+v, want POST %s on %s, allowed", row.what, step, row.route, row.target)
			}
			arguments := callArguments(row.targets, policy)
			arguments["body"] = body["body"]
			requirePairedWithCall(t, row.what, step, rig.makeCall(t, writer, "dispatch_comment", arguments, nil))
		}
	})
}

// fillCapabilityMatrixComments files the comments family's states: matrixComments and its issues,
// matrixAnchorIssue's document, the project document and the one marked deleted, the comments of
// the constants above, matrixClosedCommentIssue closed, the anchored comment and the two
// suggestions on matrixAnchorIssue's document, the second accepted, and the five comments whose
// anchors it writes itself, three on matrixAnchorIssue and two on the project document, every root
// resolved. Each case's lookup is read last, so one that finds no row fails the template naming
// its case.
func fillCapabilityMatrixComments(t *testing.T, fill capabilityMatrixFill) error {
	requireTaken(t, "create project "+matrixComments, fill.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": matrixComments, "name": matrixComments}), http.StatusCreated)
	for number, title := range []string{
		matrixCommentedIssue:     "An issue the matrix comments on",
		matrixClosedCommentIssue: "An issue the matrix closes over a resolved comment",
		matrixAnchorIssue:        "An issue whose document holds the matrix's anchors",
	} {
		if number == 0 {
			continue
		}
		created := createdIssue(t, "file "+matrixCommentsIssue(number), fill.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{"project": matrixComments, "title": title, "force": true}))
		if created.Key != matrixCommentsIssue(number) {
			return fmt.Errorf("filed %s, want %s", created.Key, matrixCommentsIssue(number))
		}
	}
	made := func(what string, response *httptest.ResponseRecorder) (string, error) {
		if response.Code != http.StatusCreated {
			return "", fmt.Errorf("%s answered %d %s, want 201", what, response.Code, response.Body)
		}
		var created struct {
			ID       string `json:"id"`
			Artifact struct {
				ID string `json:"id"`
			} `json:"artifact"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil {
			return "", fmt.Errorf("read what %s made: %w", what, err)
		}
		if created.Artifact.ID != "" {
			return created.Artifact.ID, nil
		}
		return created.ID, nil
	}
	issueDocument, err := made("the anchors' document", fill.asPerson(t, http.MethodPost, "/api/v1/issues/"+matrixCommentsIssue(matrixAnchorIssue)+"/artifacts",
		map[string]any{"name": matrixAnchorDocumentName, "content": matrixAnchorDocument}))
	if err != nil {
		return err
	}
	projectDocument, err := made("the project document", fill.asPerson(t, http.MethodPost, "/api/v1/projects/"+matrixComments+"/artifacts",
		map[string]any{"name": matrixProjectDocumentName, "content": "# Matrix notes\n\nA note the matrix comments on.\n"}))
	if err != nil {
		return err
	}
	deletedDocument, err := made("the deleted project document", fill.asPerson(t, http.MethodPost, "/api/v1/projects/"+matrixComments+"/artifacts",
		map[string]any{"name": matrixDeletedDocumentName, "content": "# Matrix notes deleted\n\nA note an earlier build deleted.\n"}))
	if err != nil {
		return err
	}
	markDeleted(t, fill.database, deletedDocument, 1)
	deletedAnchors, err := made("the anchors' deleted document", fill.asPerson(t, http.MethodPost, "/api/v1/issues/"+matrixCommentsIssue(matrixAnchorIssue)+"/artifacts",
		map[string]any{"name": matrixDeletedAnchorsName, "content": "# Matrix anchors deleted\n\nA sentence of a deleted document.\n"}))
	if err != nil {
		return err
	}
	markDeleted(t, fill.database, deletedAnchors, 1)
	createIssueAsk(t, fill.handler, matrixCommentsIssue(matrixCommentedIssue), matrixAskQuestion)
	person := `{"kind":"user","id":"` + brokerTestPerson + `"}`
	session := func(id string) string { return `{"kind":"session","id":"` + id + `"}` }
	for _, comment := range []struct{ id, issue, author, body string }{
		{matrixPersonsComment, matrixCommentsIssue(matrixCommentedIssue), person, "A comment the person wrote."},
		{matrixBrokerSessionComment, matrixCommentsIssue(matrixCommentedIssue), session(brokerTestSession), "A comment the broker's session wrote."},
		{matrixActingSessionComment, matrixCommentsIssue(matrixCommentedIssue), session(capabilityActingSession), "A comment the acting session wrote."},
		{matrixOtherSessionComment, matrixCommentsIssue(matrixCommentedIssue), session(matrixOtherSession["id"].(string)), "A comment a session no class proves wrote."},
		{matrixDeletedComment, matrixCommentsIssue(matrixCommentedIssue), person, ""},
		{matrixOpenComment, matrixCommentsIssue(matrixCommentedIssue), person, "An open comment the matrix resolves."},
		{matrixOpenCommentForActor, matrixCommentsIssue(matrixCommentedIssue), person, "An open comment a resolve naming another session asks about."},
		{matrixResolvedOnClosed, matrixCommentsIssue(matrixClosedCommentIssue), person, "A comment the person resolved before the issue closed."},
	} {
		if err := fill.exec("comment "+comment.id, `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)`,
			comment.id, comment.issue, comment.author, comment.body); err != nil {
			return err
		}
	}
	if err := fill.exec("the document's comment", `insert into comments (id, artifact_id, author, body) values ($1::uuid, $2::uuid, $3::jsonb, $4)`,
		matrixDocumentComment, projectDocument, person, "A comment of the project document."); err != nil {
		return err
	}
	if err := fill.exec("the deleted comment", `update comments set deleted_at = now(), deleted_by = $2::jsonb where id = $1::uuid`, matrixDeletedComment, person); err != nil {
		return err
	}
	if err := fill.exec("the resolved comment", `update comments set resolved = true, resolved_by = $2::jsonb, resolved_at = now() where id = $1::uuid`, matrixResolvedOnClosed, person); err != nil {
		return err
	}
	requireTaken(t, "close "+matrixCommentsIssue(matrixClosedCommentIssue),
		fill.asPerson(t, http.MethodPatch, "/api/v1/issues/"+matrixCommentsIssue(matrixClosedCommentIssue), map[string]any{"status": "done"}), http.StatusOK)
	anchorPath := "/api/v1/issues/" + matrixCommentsIssue(matrixAnchorIssue) + "/comments"
	anchor := func(quote string) map[string]any {
		return map[string]any{"artifact": issueDocument, "quote": quote}
	}
	if _, err := made("the anchored comment", fill.asPerson(t, http.MethodPost, anchorPath,
		map[string]any{"body": matrixAnchoredBody, "anchor": anchor(matrixAnchoredQuote)})); err != nil {
		return err
	}
	if _, err := made("the pending suggestion", fill.asPerson(t, http.MethodPost, anchorPath,
		map[string]any{"anchor": anchor(matrixPendingQuote), "suggestion": map[string]any{"replace_with": matrixPendingReplacement}})); err != nil {
		return err
	}
	accepted, err := made("the suggestion the person accepts", fill.asPerson(t, http.MethodPost, anchorPath,
		map[string]any{"anchor": anchor(matrixAcceptedQuote), "suggestion": map[string]any{"replace_with": matrixAcceptedReplacement}}))
	if err != nil {
		return err
	}
	requireTaken(t, "accept the suggestion", fill.asPerson(t, http.MethodPost, "/api/v1/comments/"+accepted+"/accept", nil), http.StatusOK)
	for _, anchored := range []struct {
		id, artifact, body   string
		onDocument, resolved bool
	}{
		{matrixGoneAnchorComment, capabilityMissingID, "A comment anchored to a document no row holds.", false, false},
		{matrixGoneAnchorRoot, capabilityMissingID, "A resolved root anchored to a document no row holds.", false, true},
		{matrixResolvedAnchoredRoot, issueDocument, "A resolved root anchored to the anchors' document.", false, true},
		{matrixDocumentAnchoredRoot, projectDocument, "A resolved root of the project document anchored to it.", true, true},
		{matrixDocumentGoneRoot, capabilityMissingID, "A resolved root of the project document anchored to a document no row holds.", true, true},
	} {
		// A comment names exactly one owner (comments_one_owner).
		var issue, document any = matrixCommentsIssue(matrixAnchorIssue), nil
		if anchored.onDocument {
			issue, document = nil, projectDocument
		}
		if err := fill.exec("comment "+anchored.id, `
			insert into comments (id, issue_key, artifact_id, author, body, anchor)
			values ($1::uuid, $2::text, $3::uuid, $4::jsonb, $5, jsonb_build_object('artifact_id', $6::text, 'mark_id', $7::text, 'quote', $5::text, 'version', 1, 'orphaned', false))`,
			anchored.id, issue, document, person, anchored.body, anchored.artifact, "matrix-mark-"+anchored.id); err != nil {
			return err
		}
		if !anchored.resolved {
			continue
		}
		if err := fill.exec("resolve "+anchored.id, `update comments set resolved = true, resolved_by = $2::jsonb, resolved_at = now() where id = $1::uuid`,
			anchored.id, person); err != nil {
			return err
		}
	}
	for _, each := range capabilityMatrixCommentsCases {
		for name, statement := range each.lookup {
			var id string
			if err := fill.database.Pool.QueryRow(fill.ctx, statement).Scan(&id); err != nil {
				return fmt.Errorf("look up the %s of %s/%s: %w", name, each.tool, each.state, err)
			}
		}
	}
	return nil
}

// matrixAuthorWant is the want of a correction of a comment author wrote: allowed for each class
// whose writer is author, and 403 NOT_AUTHOR from each other class a layer lets through.
func matrixAuthorWant(author []string) func(credentialClass) matrixWant {
	byClass := map[string]matrixWant{}
	for _, class := range author {
		byClass[class] = wantAllowed()
	}
	return matrixIssuesWant(wantDenied("NOT_AUTHOR"), byClass)
}

// The classes whose writer is each author the fill writes comments under: brokerTestPerson, whom
// only the browser sign-in is; the session each broker-issued token that writes proves; and the
// session the classes that prove none name in actor (capabilityActingSession).
var (
	matrixPersonWriters        = []string{"browser"}
	matrixBrokerSessionWriters = []string{"person-broker", "project-scoped", "box-sign-in"}
	matrixActingSessionWriters = []string{"writing-personal", "shared-agent", "service-token"}
)

// matrixWithheldBody is the body of a comment, which a client sends its call and leaves out of its
// check (cli-design-md, section 5.2).
var matrixWithheldBody = map[string]any{"body": "The prose the client never sends to a check."}

// matrixGoneAnchorAtCall is the step of a write that reads the document its comment's anchor names
// where no row holds that document: at-call, since no foreign key holds the anchor's key, and the
// call answers its own read's missing row (commentArtifactName) 404 NOT_FOUND (writeHandlerError).
var matrixGoneAnchorAtCall = wantRuleAtCallAnswering("NOT_FOUND", http.StatusNotFound)

// capabilityMatrixCommentsCases are the comments family's cases: a comment and a suggestion on an
// issue and on a document, the corrections of a comment, and its resolve, each on the states the
// census's rules of their routes refuse on.
var capabilityMatrixCommentsCases = []capabilityMatrixCase{
	{tool: "dispatch_comment", state: "on-an-issue",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(wantAllowed(), nil)},
	{tool: "dispatch_comment", state: "with-its-body",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, policy: map[string]any{"body": "A comment the check reads whole."},
		want: matrixIssuesWant(wantAllowed(), nil)},
	{tool: "dispatch_comment", state: "reply",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, policy: map[string]any{"reply_to": matrixPersonsComment}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(wantAllowed(), nil)},
	{tool: "dispatch_comment", state: "reply-to-another-owners-comment",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, policy: map[string]any{"reply_to": capabilityPrivateComment}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(wantDenied("INVALID_COMMENT"), nil)},
	{tool: "dispatch_comment", state: "reply-to-no-id",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, policy: map[string]any{"reply_to": "not-a-comment-id"}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(wantDenied("INVALID_COMMENT"), nil)},
	{tool: "dispatch_comment", state: "reply-to-a-deleted-comment",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, policy: map[string]any{"reply_to": matrixDeletedComment}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(wantDenied("POST_DELETED"), nil)},
	{tool: "dispatch_comment", state: "reply-to-an-anchored-root",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixAnchorIssue)}, lookup: map[string]string{"reply_to": matrixAnchoredID}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(wantRuleAtCall("REQUEST_TOO_LARGE"), nil)},
	// A reply reopens a resolved root, whose anchor's document its write reads
	// (commentAnchorDocument), on an issue and on the project document alike: standing, the reply
	// is at-call at the root's margin record, as any reply to an anchored root is; gone, at the
	// read.
	{tool: "dispatch_comment", state: "reply-reopening-an-anchored-root",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixAnchorIssue)}, policy: map[string]any{"reply_to": matrixResolvedAnchoredRoot},
		withheld: matrixWithheldBody, want: matrixIssuesWant(wantRuleAtCall("REQUEST_TOO_LARGE"), nil)},
	{tool: "dispatch_comment", state: "reply-reopening-a-root-whose-anchored-document-is-gone",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixAnchorIssue)}, policy: map[string]any{"reply_to": matrixGoneAnchorRoot},
		withheld: matrixWithheldBody, want: matrixIssuesWant(matrixGoneAnchorAtCall, nil)},
	{tool: "dispatch_comment", state: "reply-reopening-an-anchored-root-of-the-project-document",
		lookup: map[string]string{"artifact": matrixProjectDocumentID}, policy: map[string]any{"reply_to": matrixDocumentAnchoredRoot},
		withheld: matrixWithheldBody, want: matrixIssuesWant(wantRuleAtCall("REQUEST_TOO_LARGE"), nil)},
	{tool: "dispatch_comment", state: "reply-reopening-a-root-of-the-project-document-whose-anchored-document-is-gone",
		lookup: map[string]string{"artifact": matrixProjectDocumentID}, policy: map[string]any{"reply_to": matrixDocumentGoneRoot},
		withheld: matrixWithheldBody, want: matrixIssuesWant(matrixGoneAnchorAtCall, nil)},
	{tool: "dispatch_comment", state: "turn-outside-an-ask",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, policy: map[string]any{"turn": "agent"}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(wantDenied("TURN_REQUIRES_ASK"), nil)},
	{tool: "dispatch_comment", state: "body-holding-an-ask-block",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, policy: map[string]any{"body": theDecisionBlock},
		want:       matrixIssuesWant(wantDenied("DECISION_BLOCK_IN_BODY"), nil),
		restricted: matrixBodyBeforeTheTarget("DECISION_BLOCK_IN_BODY")},
	{tool: "dispatch_comment", state: "missing-issue",
		targets: map[string]string{"issue": matrixCommentsIssue(999)}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(wantTargetNotReadable(), map[string]matrixWant{"project-scoped": wantDenied("PROJECT_SCOPE")})},
	{tool: "dispatch_comment", state: "missing-project-document",
		targets: map[string]string{"artifact": capabilityMissingID}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(wantTargetNotReadable(), map[string]matrixWant{"project-scoped": wantDenied("PROJECT_SCOPE")})},
	{tool: "dispatch_comment", state: "actor-of-another-session",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, policy: map[string]any{"actor": matrixOtherSession}, withheld: matrixWithheldBody,
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixIssuesWant(wantAllowed(), matrixProvingSession)},
	{tool: "dispatch_comment", state: "project-document",
		lookup: map[string]string{"artifact": matrixProjectDocumentID}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(wantAllowed(), nil)},
	{tool: "dispatch_comment", state: "issue-document",
		lookup: map[string]string{"artifact": matrixIssueDocumentID}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(wantDenied("ARTIFACT_LINKED"), nil)},
	{tool: "dispatch_comment", state: "deleted-project-document",
		lookup: map[string]string{"artifact": matrixDeletedDocumentID}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(wantDenied("ARTIFACT_DELETED"), nil)},
	{tool: "dispatch_comment", state: "anchored-to-a-quote",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixAnchorIssue)}, lookup: map[string]string{"artifact": matrixIssueDocumentID},
		policy: map[string]any{"quote": "Matrix anchors"}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(wantRuleAtCall("TARGET_NOT_FOUND"), nil)},
	{tool: "dispatch_comment", state: "anchored-on-the-project-document",
		lookup: map[string]string{"artifact": matrixProjectDocumentID}, policy: map[string]any{"quote": "A note the matrix comments on."}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(wantRuleAtCall("TARGET_NOT_FOUND"), nil)},
	{tool: "dispatch_comment", state: "anchored-to-a-deleted-document",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixAnchorIssue)}, lookup: map[string]string{"artifact": matrixDeletedAnchorsID},
		policy: map[string]any{"quote": "A sentence of a deleted document."}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(wantDenied("ARTIFACT_DELETED"), nil)},
	{tool: "dispatch_comment", state: "a-quote-with-no-document",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixAnchorIssue)}, policy: map[string]any{"quote": "Matrix anchors"}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(wantDenied("INVALID_ANCHOR"), nil)},
	{tool: "dispatch_comment", state: "anchored-to-no-document",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixAnchorIssue)}, policy: map[string]any{"quote": "Matrix anchors", "artifact": "matrix-no-such-document"},
		withheld: matrixWithheldBody, want: matrixIssuesWant(wantDenied("NOT_FOUND"), nil)},
	{tool: "dispatch_comment", state: "reply-to-an-ask",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, lookup: map[string]string{"reply_to_ask": matrixAskID},
		policy: map[string]any{"turn": "agent"}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(wantAllowed(), nil)},
	{tool: "dispatch_comment", state: "reply-to-another-issues-ask",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, lookup: map[string]string{"reply_to_ask": matrixPrivateAskID}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(wantDenied("INVALID_COMMENT"), nil)},
	{tool: "dispatch_comment", state: "reply-to-an-ask-with-no-id",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, policy: map[string]any{"reply_to_ask": "not-an-ask-id"}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(wantDenied("ASK_ID_INPUT"), nil)},
	// Text answers on capabilityTitled, an issue of brokerTestProject, the one project the
	// delegated class's token names: the delegation admits the first, and its body and target rules
	// refuse the delegated class the others (delegatedTargetRefusal), where every other class meets
	// the comment's own rules.
	{tool: "dispatch_comment", state: "in-the-delegated-project",
		targets: map[string]string{"issue": capabilityTitled}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(wantAllowed(), nil), delegated: &matrixDelegatedAllowed},
	{tool: "dispatch_comment", state: "in-the-delegated-project-naming-a-session",
		targets: map[string]string{"issue": capabilityTitled}, policy: map[string]any{"body": "[planner](dispatch://agent/s1) please look."},
		want: matrixIssuesWant(wantAllowed(), nil)},
	{tool: "dispatch_comment", state: "in-the-delegated-project-replying-to-another-projects-comment",
		targets: map[string]string{"issue": capabilityTitled}, policy: map[string]any{"reply_to": capabilityPrivateComment}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(wantDenied("INVALID_COMMENT"), nil)},
	{tool: "dispatch_comment", state: "in-the-delegated-project-answering-another-projects-ask",
		targets: map[string]string{"issue": capabilityTitled}, lookup: map[string]string{"reply_to_ask": matrixPrivateAskID}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(wantDenied("INVALID_COMMENT"), nil)},
	{tool: "dispatch_comment", state: "in-the-delegated-project-quoting-no-document",
		targets: map[string]string{"issue": capabilityTitled}, policy: map[string]any{"quote": "A sentence no document of the issue holds."},
		withheld: matrixWithheldBody, want: matrixIssuesWant(wantDenied("INVALID_ANCHOR"), nil)},

	{tool: "dispatch_suggest", state: "a-quote-of-the-issues-document",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixAnchorIssue)}, lookup: map[string]string{"artifact": matrixIssueDocumentID},
		policy: map[string]any{"quote": matrixPendingQuote, "replace_with": "A sentence the matrix suggests."},
		want:   matrixIssuesWant(wantRuleAtCall("TARGET_NOT_FOUND"), nil)},
	{tool: "dispatch_suggest", state: "a-quote-of-the-project-document",
		lookup: map[string]string{"artifact": matrixProjectDocumentID},
		policy: map[string]any{"quote": "A note the matrix comments on.", "replace_with": "A note the matrix suggests."},
		want:   matrixIssuesWant(wantRuleAtCall("TARGET_NOT_FOUND"), nil)},
	{tool: "dispatch_suggest", state: "on-a-closed-issue",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixClosedCommentIssue)},
		policy:  map[string]any{"quote": "A sentence of a closed issue.", "replace_with": "A sentence the matrix suggests."},
		want:    matrixIssuesWant(wantDenied("ISSUE_CLOSED"), nil)},
	// A suggestion carries a member no text answer may (delegatedBodyRefusal).
	{tool: "dispatch_suggest", state: "in-the-delegated-project",
		targets: map[string]string{"issue": capabilityTitled},
		policy:  map[string]any{"quote": "A sentence no document of the issue holds.", "replace_with": "A sentence the matrix suggests."},
		want:    matrixIssuesWant(wantDenied("INVALID_ANCHOR"), nil)},

	{tool: "dispatch_edit_comment", state: "persons-comment",
		targets: map[string]string{"comment": matrixPersonsComment}, withheld: matrixWithheldBody,
		want: matrixAuthorWant(matrixPersonWriters)},
	{tool: "dispatch_edit_comment", state: "private-comment",
		targets: map[string]string{"comment": capabilityPrivateComment}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(wantTargetHidden(), map[string]matrixWant{"browser": wantAllowed(), "project-scoped": wantDenied("PROJECT_SCOPE")})},
	{tool: "dispatch_edit_comment", state: "broker-sessions-comment",
		targets: map[string]string{"comment": matrixBrokerSessionComment}, policy: map[string]any{"body": "The broker's session rewords its comment."},
		want: matrixAuthorWant(matrixBrokerSessionWriters)},
	{tool: "dispatch_edit_comment", state: "acting-sessions-comment",
		targets: map[string]string{"comment": matrixActingSessionComment}, withheld: matrixWithheldBody,
		want: matrixAuthorWant(matrixActingSessionWriters)},
	{tool: "dispatch_edit_comment", state: "deleted-comment",
		targets: map[string]string{"comment": matrixDeletedComment}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(wantDenied("NOT_AUTHOR"), map[string]matrixWant{"browser": wantDenied("POST_DELETED")})},
	{tool: "dispatch_edit_comment", state: "anchored-comment",
		lookup: map[string]string{"comment": matrixAnchoredID}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(wantDenied("NOT_AUTHOR"), map[string]matrixWant{"browser": wantRuleAtCall("REQUEST_TOO_LARGE")})},
	{tool: "dispatch_edit_comment", state: "anchored-to-a-gone-document",
		targets: map[string]string{"comment": matrixGoneAnchorComment}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(wantDenied("NOT_AUTHOR"), map[string]matrixWant{"browser": matrixGoneAnchorAtCall})},
	{tool: "dispatch_edit_comment", state: "body-holding-an-ask-block",
		targets: map[string]string{"comment": matrixOpenComment}, policy: map[string]any{"body": theDecisionBlock},
		want: matrixIssuesWant(wantDenied("DECISION_BLOCK_IN_BODY"), nil)},
	{tool: "dispatch_edit_comment", state: "actor-of-another-session",
		targets: map[string]string{"comment": matrixOtherSessionComment}, policy: map[string]any{"actor": matrixOtherSession}, withheld: matrixWithheldBody,
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixIssuesWant(wantAllowed(), matrixWithProvingSession(map[string]matrixWant{"browser": wantDenied("NOT_AUTHOR")}))},
	{tool: "dispatch_edit_comment", state: "missing-comment",
		targets: map[string]string{"comment": capabilityMissingID}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(wantTargetHidden(), map[string]matrixWant{"project-scoped": wantDenied("PROJECT_SCOPE")})},

	{tool: "dispatch_delete_comment", state: "persons-comment",
		targets: map[string]string{"comment": matrixPersonsComment},
		want:    matrixAuthorWant(matrixPersonWriters)},
	{tool: "dispatch_delete_comment", state: "broker-sessions-comment",
		targets: map[string]string{"comment": matrixBrokerSessionComment},
		want:    matrixAuthorWant(matrixBrokerSessionWriters)},
	{tool: "dispatch_delete_comment", state: "acting-sessions-comment",
		targets: map[string]string{"comment": matrixActingSessionComment},
		want:    matrixAuthorWant(matrixActingSessionWriters)},
	{tool: "dispatch_delete_comment", state: "deleted-comment",
		targets: map[string]string{"comment": matrixDeletedComment},
		want:    matrixIssuesWant(wantDenied("NOT_AUTHOR"), map[string]matrixWant{"browser": wantDenied("POST_DELETED")})},
	{tool: "dispatch_delete_comment", state: "anchored-comment",
		lookup: map[string]string{"comment": matrixAnchoredID},
		want:   matrixIssuesWant(wantDenied("NOT_AUTHOR"), map[string]matrixWant{"browser": wantRuleAtCall("REQUEST_TOO_LARGE")})},
	{tool: "dispatch_delete_comment", state: "anchored-to-a-gone-document",
		targets: map[string]string{"comment": matrixGoneAnchorComment},
		want:    matrixIssuesWant(wantDenied("NOT_AUTHOR"), map[string]matrixWant{"browser": matrixGoneAnchorAtCall})},
	{tool: "dispatch_delete_comment", state: "pending-suggestion",
		lookup: map[string]string{"comment": matrixPendingID},
		want:   matrixIssuesWant(wantDenied("NOT_AUTHOR"), map[string]matrixWant{"browser": wantRuleAtCall("INVALID_OP")})},
	{tool: "dispatch_delete_comment", state: "actor-of-another-session",
		targets: map[string]string{"comment": matrixOtherSessionComment}, policy: map[string]any{"actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixIssuesWant(wantAllowed(), matrixWithProvingSession(map[string]matrixWant{"browser": wantDenied("NOT_AUTHOR")}))},
	{tool: "dispatch_delete_comment", state: "missing-comment",
		targets: map[string]string{"comment": capabilityMissingID},
		want:    matrixIssuesWant(wantTargetHidden(), map[string]matrixWant{"project-scoped": wantDenied("PROJECT_SCOPE")})},
	// capabilityPrivateComment is brokerTestPerson's comment of capabilityPrivateIssue: the browser
	// sign-in, its author, alone reads it, and every other class's step is a missing comment's.
	{tool: "dispatch_delete_comment", state: "private-comment",
		targets: map[string]string{"comment": capabilityPrivateComment},
		want:    matrixIssuesWant(wantTargetHidden(), map[string]matrixWant{"browser": wantAllowed(), "project-scoped": wantDenied("PROJECT_SCOPE")})},

	{tool: "dispatch_resolve_comment", state: "open-comment",
		targets: map[string]string{"comment": matrixOpenComment},
		want:    matrixIssuesWant(wantAllowed(), nil)},
	{tool: "dispatch_resolve_comment", state: "private-comment",
		targets: map[string]string{"comment": capabilityPrivateComment},
		want:    matrixIssuesWant(wantTargetHidden(), map[string]matrixWant{"browser": wantAllowed(), "project-scoped": wantDenied("PROJECT_SCOPE")})},
	{tool: "dispatch_resolve_comment", state: "anchored-comment",
		lookup: map[string]string{"comment": matrixAnchoredID},
		want:   matrixIssuesWant(wantRuleAtCall("REQUEST_TOO_LARGE"), nil)},
	{tool: "dispatch_resolve_comment", state: "anchored-to-a-gone-document",
		targets: map[string]string{"comment": matrixGoneAnchorComment},
		want:    matrixIssuesWant(matrixGoneAnchorAtCall, nil)},
	{tool: "dispatch_resolve_comment", state: "resolved-on-a-closed-issue",
		targets: map[string]string{"comment": matrixResolvedOnClosed},
		want:    matrixIssuesWant(wantDenied("ISSUE_CLOSED"), map[string]matrixWant{"browser": wantAllowed()})},
	{tool: "dispatch_resolve_comment", state: "accepted-suggestion",
		lookup: map[string]string{"comment": matrixAcceptedID},
		want:   matrixIssuesWant(wantDenied("ALREADY_ACTIONED"), map[string]matrixWant{"browser": wantAllowed()})},
	{tool: "dispatch_resolve_comment", state: "actor-of-another-session",
		targets: map[string]string{"comment": matrixOpenCommentForActor}, policy: map[string]any{"actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixIssuesWant(wantAllowed(), matrixProvingSession)},
	{tool: "dispatch_resolve_comment", state: "in-the-delegated-project",
		targets: map[string]string{"comment": chosenID(capabilityCommentPrefix, 1)},
		want:    matrixIssuesWant(wantAllowed(), nil), delegated: &matrixDelegatedAllowed},
	{tool: "dispatch_resolve_comment", state: "missing-comment",
		targets: map[string]string{"comment": capabilityMissingID},
		want:    matrixIssuesWant(wantTargetHidden(), map[string]matrixWant{"project-scoped": wantDenied("PROJECT_SCOPE")})},
}

// matrixWithProvingSession is byClass with the refusal of a body naming another session than the
// one the class's broker token proves (matrixProvingSession).
func matrixWithProvingSession(byClass map[string]matrixWant) map[string]matrixWant {
	merged := map[string]matrixWant{}
	for class, want := range byClass {
		merged[class] = want
	}
	for class, want := range matrixProvingSession {
		merged[class] = want
	}
	return merged
}

// The comments family's census states. Each reason is a string constant, the one form the census
// reads (internal/lint/capabilitycensus).
var _ = capabilityMatrixStates{
	"api.sessionActorOf": {cases: []string{"dispatch_comment/actor-of-another-session", "dispatch_edit_comment/actor-of-another-session",
		"dispatch_delete_comment/actor-of-another-session", "dispatch_resolve_comment/actor-of-another-session"}},
	"api.artifactDeletedError": {cases: []string{"dispatch_comment/deleted-project-document", "dispatch_comment/anchored-to-a-deleted-document"}},
	"PATCH /api/v2/comments/{id} api.artifactDeletedError": {noFixture: "the correction reads the comment's owner with readsDeleted " +
		"(lockOwnerOfComment), so ownerStatus never asks it"},
	"DELETE /api/v2/comments/{id} api.artifactDeletedError": {noFixture: "the correction reads the comment's owner with readsDeleted " +
		"(lockOwnerOfComment), so ownerStatus never asks it"},
	"PUT /api/v2/comments/{id}/state api.artifactDeletedError": {noInput: "dispatch_resolve_comment's fixed body, state: resolved, leaves out " +
		"the accept and the reject, the branches that read the anchored document live (suggestionActionRefusal); every state reads the owner " +
		"with readsDeleted (lockOwnerOfComment)"},
	"api.refuseNoProjectDocument":                           {cases: []string{"dispatch_comment/issue-document"}},
	"api.server.loadOwnedComment":                           {cases: []string{"dispatch_comment/reply-to-another-owners-comment"}},
	"api.server.normalizeCommentThreadTarget":               {cases: []string{"dispatch_comment/reply-to-a-deleted-comment", "dispatch_comment/reply-to-no-id"}},
	"api.commentTurnRefusal":                                {cases: []string{"dispatch_comment/turn-outside-an-ask"}},
	"itemblocks.Check":                                      {cases: []string{"dispatch_comment/body-holding-an-ask-block", "dispatch_edit_comment/body-holding-an-ask-block"}},
	"api.notTheAuthorRefusal":                               {cases: []string{"dispatch_edit_comment/persons-comment", "dispatch_delete_comment/persons-comment"}},
	"api.commentCorrectionRefusal":                          {cases: []string{"dispatch_edit_comment/deleted-comment", "dispatch_delete_comment/deleted-comment"}},
	"api.refuseClosed":                                      {cases: []string{"dispatch_resolve_comment/resolved-on-a-closed-issue", "dispatch_suggest/on-a-closed-issue"}},
	"POST /api/v2/artifacts/{id}/comments api.refuseClosed": {noFixture: "a project document is never closed (ownerStatus answers it open)"},
	"api.commentStateChange":                                {cases: []string{"dispatch_resolve_comment/accepted-suggestion"}},
	"api.suggestionActionRefusal": {noInput: "dispatch_resolve_comment's fixed body, state: resolved, the one binding of " +
		"PUT /api/v2/comments/{id}/state, leaves out the accept and the reject"},
	"api.reopenRefusal": {noInput: "dispatch_resolve_comment's fixed body, state: resolved, the one binding of " +
		"PUT /api/v2/comments/{id}/state, leaves out the reopen"},
	"api.carriedBlocksRefusal": {noInput: "dispatch_edit_comment declares no blocks and no base_revision, so no planned step carries the block " +
		"ids the index refuses"},
	"api.server.describeAsk":        {cases: []string{"dispatch_comment/reply-to-another-issues-ask"}},
	"api.server.anchorDocument":     {cases: []string{"dispatch_comment/a-quote-with-no-document"}},
	"api.server.askIDInputForOwner": {cases: []string{"dispatch_comment/reply-to-an-ask-with-no-id"}},
	"api.server.threadHeadFrom": {noFixture: "it refuses a reply_to chain deeper than parentDepthCap, which no write of this server stores: " +
		"a reply's reply_to is its thread's head"},
	"api.scanComment": {noFixture: "the path's comment is read first, on the pool before any transaction opens (requireReadCommentV2), " +
		"which refuses one no row holds (404 COMMENT_NOT_FOUND, or 403 PROJECT_SCOPE to a credential that names a project), and a " +
		"reply's root is held by reply_to's foreign key; no statement of this server deletes a comment, so each comment it reads exists"},
	"POST /api/v2/issues/{key}/comments the function literal at internal/dispatch/api/owner.go:232 in api.pooledOwnerRead": {
		noFixture: "the owner it reads is the path's issue, which the handler reads first, on the pool before it (requireIssueV2), " +
			"answering 404 ISSUE_NOT_FOUND where no row holds it, and no statement of this server deletes an issue, so the issue it reads exists"},
	"POST /api/v2/artifacts/{id}/comments the function literal at internal/dispatch/api/owner.go:232 in api.pooledOwnerRead": {
		noFixture: "the owner it reads is the path's project document, which the handler reads first, on the pool before it " +
			"(documentOwnerOf), answering 404 where no row holds it, and the one statement that deletes a document, its removal, " +
			"never takes a project document, so the document it reads exists"},
	"PATCH /api/v2/comments/{id} api.actingPersonOf":          {noInput: "no planned step sends the session query parameter, the one value actingPersonOf refuses"},
	"DELETE /api/v2/comments/{id} api.actingPersonOf":         {noInput: "no planned step sends the session query parameter, the one value actingPersonOf refuses"},
	"PUT /api/v2/comments/{id}/state api.actingPersonOf":      {noInput: "no planned step sends the session query parameter, the one value actingPersonOf refuses"},
	"PATCH /api/v2/comments/{id} api.ownerStatus":             {noFixture: "the owner is a stored comment's, which names exactly one of an issue and a document (comments_one_owner)"},
	"DELETE /api/v2/comments/{id} api.ownerStatus":            {noFixture: "the owner is a stored comment's, which names exactly one of an issue and a document (comments_one_owner)"},
	"PUT /api/v2/comments/{id}/state api.ownerStatus":         {noFixture: "the owner is a stored comment's, which names exactly one of an issue and a document (comments_one_owner)"},
	"POST /api/v2/issues/{key}/comments refs.PlanItemIndex":   {noFixture: "it indexes the body itemblocks.Check parsed and bounded first, and its refusals are that parse's"},
	"POST /api/v2/artifacts/{id}/comments refs.PlanItemIndex": {noFixture: "it indexes the body itemblocks.Check parsed and bounded first, and its refusals are that parse's"},
	"PATCH /api/v2/comments/{id} refs.PlanItemIndex":          {noFixture: "it indexes the body itemblocks.Check parsed and bounded first, and its refusals are that parse's"},
	"POST /api/v2/issues/{key}/comments api.server.readAnchorArtifact": {noInput: "an issue's anchor document is read by the issue's key, " +
		"which refuses nothing of its own"},
	"POST /api/v2/artifacts/{id}/comments api.server.readAnchorArtifact": {noInput: "the row sends the path's document as the anchor's " +
		"(goingCommentMembers' artifact joins the anchor), so the anchor always targets this document"},
	"POST /api/v2/issues/{key}/comments docs.ScanArtifact": {cases: []string{"dispatch_comment/anchored-to-no-document"}},
	"POST /api/v2/artifacts/{id}/comments docs.ScanArtifact": {noFixture: "the anchor's document is read by the path's id, the project " +
		"document the handler reads first (documentOwnerOf), which answers 404 where no row holds it and refuses an issue's document and " +
		"a conversation's file, and the one statement that deletes a document, its removal, never takes a project document, so its row exists"},
	"POST /api/v2/issues/{key}/comments api.server.queryOwnerAsks":     {noFixture: "the owner is the path's issue, one owner"},
	"POST /api/v2/artifacts/{id}/comments api.server.queryOwnerAsks":   {noFixture: "the owner is the path's document, one owner"},
	"POST /api/v2/issues/{key}/comments api.server.planReplyBlock":     {noInput: "dispatch_comment and dispatch_suggest declare no reply_to_block"},
	"POST /api/v2/artifacts/{id}/comments api.server.planReplyBlock":   {noInput: "dispatch_comment and dispatch_suggest declare no reply_to_block"},
	"POST /api/v2/issues/{key}/comments api.namedBlock.setQuote":       {noInput: "dispatch_comment and dispatch_suggest declare no reply_to_block"},
	"POST /api/v2/artifacts/{id}/comments api.namedBlock.setQuote":     {noInput: "dispatch_comment and dispatch_suggest declare no reply_to_block"},
	"POST /api/v2/issues/{key}/comments pmdoc.Parse":                   {noInput: "dispatch_comment and dispatch_suggest declare no reply_to_block"},
	"POST /api/v2/artifacts/{id}/comments pmdoc.Parse":                 {noInput: "dispatch_comment and dispatch_suggest declare no reply_to_block"},
	"POST /api/v2/issues/{key}/comments pmdoc.QuoteFinder.FindPlain":   {noInput: "dispatch_comment and dispatch_suggest declare no reply_to_block"},
	"POST /api/v2/artifacts/{id}/comments pmdoc.QuoteFinder.FindPlain": {noInput: "dispatch_comment and dispatch_suggest declare no reply_to_block"},
	"POST /api/v2/issues/{key}/comments refs.CurrentItemBlockText":     {noInput: "dispatch_comment and dispatch_suggest declare no reply_to_block"},
	"POST /api/v2/artifacts/{id}/comments refs.CurrentItemBlockText":   {noInput: "dispatch_comment and dispatch_suggest declare no reply_to_block"},
	"POST /api/v2/issues/{key}/comments refs.PlanItemIfOwed":           {noInput: "dispatch_comment and dispatch_suggest declare no reply_to_block"},
	"POST /api/v2/artifacts/{id}/comments refs.PlanItemIfOwed":         {noInput: "dispatch_comment and dispatch_suggest declare no reply_to_block"},
	"POST /api/v2/issues/{key}/comments graphstore.VisibilityFor":      {noInput: "dispatch_comment and dispatch_suggest declare no visibility"},
	"POST /api/v2/artifacts/{id}/comments graphstore.VisibilityFor":    {noInput: "dispatch_comment and dispatch_suggest declare no visibility"},
}
