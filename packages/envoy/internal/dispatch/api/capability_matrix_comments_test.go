package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const matrixComments = "MXCOM"

const (
	matrixCommentedIssue = iota + 1
	matrixClosedCommentIssue
	matrixAnchorIssue
)

func matrixCommentsIssue(number int) string {
	return matrixComments + "-" + strconv.Itoa(number)
}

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
	matrixOwnerlessComment     = "c0aa0000-0000-4000-8000-00000000000f"
	matrixIssueTwin            = matrixTwinPrefix + "-0000-4000-8000-000000000001"
	matrixDocumentTwin         = matrixTwinPrefix + "-0000-4000-8000-000000000002"
	matrixTwinPrefix           = "c0aa0001"
)

const (
	matrixAnchoredQuote  = "The first sentence the matrix anchors a comment to."
	matrixPendingQuote   = "The second sentence a pending suggestion replaces."
	matrixAcceptedQuote  = "The third sentence an accepted suggestion replaced."
	matrixAnchorDocument = "# Matrix anchors\n\n" + matrixAnchoredQuote + "\n\n" + matrixPendingQuote + "\n\n" + matrixAcceptedQuote + "\n"
)

const (
	matrixProjectDocumentName = "Matrix notes"
	matrixDeletedDocumentName = "Matrix notes deleted"
	matrixAnchorDocumentName  = "Matrix anchors"
	matrixDeletedAnchorsName  = "Matrix anchors deleted"
	matrixAskQuestion         = "Which sentence should the matrix keep?"
	matrixAnchoredBody        = "A comment anchored to the first sentence."
	matrixAnchoredReplyBody   = "A reply in the thread anchored to the first sentence."
	matrixPendingReplacement  = "The second sentence as the suggestion writes it."
	matrixAcceptedReplacement = "The third sentence as the accepted suggestion wrote it."
)

const (
	matrixProjectDocumentID = `select id::text from artifacts where project_key = '` + matrixComments +
		`' and issue_key is null and name = '` + matrixProjectDocumentName + `'`
	matrixDeletedDocumentID = `select id::text from artifacts where project_key = '` + matrixComments +
		`' and issue_key is null and name = '` + matrixDeletedDocumentName + `'`
	matrixIssueDocumentID  = `select id::text from artifacts where issue_key = '` + matrixComments + `-3' and name = '` + matrixAnchorDocumentName + `'`
	matrixAnchoredID       = `select id::text from comments where issue_key = '` + matrixComments + `-3' and body = '` + matrixAnchoredBody + `'`
	matrixAnchoredReplyID  = `select id::text from comments where issue_key = '` + matrixComments + `-3' and body = '` + matrixAnchoredReplyBody + `'`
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
	tests:   []func(*testing.T){TestCapabilityMatrixComments1, TestCapabilityMatrixComments2, TestCapabilityMatrixComments3},
	unreadableTests: []func(*testing.T){
		TestARowItsCallerMayNotReadAnswersAsAnIDNoRowHoldsInEachMatrixStateOfComments1,
		TestARowItsCallerMayNotReadAnswersAsAnIDNoRowHoldsInEachMatrixStateOfComments2,
		TestARowItsCallerMayNotReadAnswersAsAnIDNoRowHoldsInEachMatrixStateOfComments3,
	},
})

func TestCapabilityMatrixComments1(t *testing.T) {
	fillCapabilityMatrixAlone(t, "comments")
	t.Parallel()
	runCapabilityMatrix(t, "comments")
}

func TestCapabilityMatrixComments2(t *testing.T) {
	fillCapabilityMatrixAlone(t, "comments")
	t.Parallel()
	runCapabilityMatrix(t, "comments")
}

func TestCapabilityMatrixComments3(t *testing.T) {
	fillCapabilityMatrixAlone(t, "comments")
	t.Parallel()
	runCapabilityMatrix(t, "comments")
}

func TestAnOwnerlessCommentIsRefusedWhileNoProjectIsPrivate(t *testing.T) {
	fillCapabilityMatrixAlone(t, "comments")
	t.Parallel()
	family := capabilityMatrixFamilies["comments"]
	rig := newCapabilityMatrixRig(t, family, "browser")
	leaveNoPrivateProject(t, rig.capabilityRig)
	for _, class := range rig.classes {
		t.Run(class.name, func(t *testing.T) {
			for _, each := range family.cases {
				if each.targets["comment"] == matrixOwnerlessComment {
					capabilityMatrixRig{capabilityRig: rig.capabilityRig, class: class}.run(t, each)
				}
			}
		})
	}
}

func TestEachOwnerlessCommentGateIsJudgedAtItsLayer(t *testing.T) {
	fillCapabilityMatrixAlone(t, "comments")
	t.Parallel()
	rig := newCapabilityMatrixRig(t, capabilityMatrixFamilies["comments"], "browser")
	served := rig.check.served
	actor := model.Actor{Kind: "user", ID: brokerTestPerson, Credential: personCredential, Proven: true}
	caller := ruleCaller{actor: actor, human: true, credential: actor.Credential, viewer: *model.ServerViewer}
	for _, name := range []string{"PATCH /api/v2/comments/{id}", "DELETE /api/v2/comments/{id}", "PUT /api/v2/comments/{id}/state"} {
		route := tableRoute(t, name)
		for _, wrap := range []func(*server, apiRoute, http.HandlerFunc) http.HandlerFunc{
			(*server).holdToSight, (*server).refuseOwnerlessCommentAfterDecoder,
		} {
			found := false
			for index, layer := range routeLayerTable() {
				if reflect.ValueOf(layer.wrap).Pointer() != reflect.ValueOf(wrap).Pointer() {
					continue
				}
				found = true
				if !layer.applies(route) {
					t.Fatalf("%s: layer %d does not apply", name, index)
				}
				for _, row := range []struct {
					id     string
					passes bool
				}{
					{matrixOwnerlessComment, false},
					{matrixPersonsComment, true},
					{capabilityMissingID, true},
					{"not-a-comment-id", true},
				} {
					t.Run(fmt.Sprintf("%s/layer-%d/%s", name, index, row.id), func(t *testing.T) {
						path := strings.Replace(route.Pattern, "{id}", row.id, 1)
						request := httptest.NewRequest(route.Method, path, nil)
						request.SetPathValue("id", row.id)
						request = admitCaller(request, resolvedCaller{actor: actor, human: true})
						request = versionedRequest(route, request.WithContext(withHeldViewer(request.Context(), caller.viewer)))
						gate := gateVerdict(t, func(next http.HandlerFunc) http.HandlerFunc {
							return layer.wrap(served, route, next)
						}, request)
						judged, err := layer.judge(served, request.Context(), rig.check.database.Pool, caller,
							&ruleStep{route: &route, path: stepPath{"id": row.id}}, nil)
						judge := judgeVerdict(t, served, request, judged, err)
						if gate != judge || gate.passed != row.passes ||
							!gate.passed && (gate.refusal.status != http.StatusForbidden || gate.refusal.code != "THREAD_FORBIDDEN") {
							t.Errorf("the gate answers %+v and its judge %+v, want both to pass %t or refuse 403 THREAD_FORBIDDEN", gate, judge, row.passes)
						}
					})
				}
			}
			if !found {
				t.Fatalf("%s: no layer wraps the comment gate", name)
			}
		}
	}
}

func TestTheCheckOfACommentThatMentionsASessionAsksNoListener(t *testing.T) {
	fixture := fillCapabilityMatrixAlone(t, "comments")
	t.Parallel()
	listener, heard := newMentionListener(t)
	lookups := func() int {
		heard.mu.Lock()
		defer heard.mu.Unlock()
		return heard.lookupsAnswered
	}
	issuer := newServiceTokenIssuer(t)
	check, call := capabilityTwins(t, fixture, testServerOptions{oidc: issuer.verifier(t), envoyURL: listener.URL})
	cut := asof.CutAt(databaseClock(t, check.database).Add(-time.Hour))
	rig := capabilityRig{check: check, call: call, classes: credentialClasses(t, issuer, cut, check, call)}
	writer := rig.class(t, "person-broker")
	targets := map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}
	policy := map[string]any{"body": "[planner](dispatch://agent/s1) please look."}
	step := oneStep(t, "a comment that mentions a session", rig.ask(t, writer, "dispatch_comment", targets, policy).answer)
	if answered := lookups(); answered != 0 {
		t.Errorf("the check of a comment that mentions a session made %d listener lookups, want none", answered)
	}
	if step.Verdict != "allowed" {
		t.Errorf("a comment that mentions a session answered %+v, want allowed", step)
	}
	written := rig.makeCall(t, writer, "dispatch_comment", callArguments(targets, policy), nil)
	requirePairedWithCall(t, "a comment that mentions a session", step, written)
	var comment struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(written.body), &comment); err != nil || comment.ID == "" {
		t.Fatalf("read the created comment's id from %s: %v", written.body, err)
	}
	awaitIntentsSettled(t, call.database, comment.ID)
	if lookups() == 0 {
		t.Error("the relay of the comment's mention made no listener lookup")
	}
}

// requireReplyOnEachRoute holds the answer about a reply that names only its comment, which the check
// has not read, to one step on the route of an issue and one on that of a document, each as want.
func requireReplyOnEachRoute(t *testing.T, what string, answer capabilityAnswerForTest, want capabilityStepForTest) {
	t.Helper()
	want.Method = http.MethodPost
	onIssue, onDocument := want, want
	onIssue.Route, onDocument.Route = "/api/v2/issues/{key}/comments", "/api/v2/artifacts/{id}/comments"
	if answer.Decision != want.Verdict || len(answer.Gaps) != 0 || !slices.Equal(answer.Steps, []capabilityStepForTest{onIssue, onDocument}) {
		t.Errorf("%s answered %+v, want %s with no gap and the steps %+v and %+v", what, answer, want.Verdict, onIssue, onDocument)
	}
}

func TestAReplyIsJudgedOnItsNamedOwner(t *testing.T) {
	fillCapabilityMatrixAlone(t, "comments")
	t.Parallel()
	matrix := newCapabilityMatrixRig(t, capabilityMatrixFamilies["comments"], "project-scoped")
	rig, scoped := matrix.capabilityRig, matrix.class
	replies := []string{capabilityPrivateComment, capabilityMissingID}
	rig.requireRowsHeld(t, "a reply to a private comment", capabilityPrivateComment)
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
		reader := rig.class(t, "read-only-broker")
		refused := rig.makeCall(t, reader, "dispatch_comment", map[string]any{"issue": matrixCommentsIssue(matrixCommentedIssue), "body": body["body"]}, nil)
		var refusal refusalAnswer
		if err := json.Unmarshal([]byte(refused.body), &refusal); err != nil {
			t.Fatalf("a reader's comment answered %d %s, which is no refusal: %v", refused.status, refused.body, err)
		}
		for _, row := range []struct {
			class     credentialClass
			want      capabilityStepForTest
			looksItUp bool
		}{
			{scoped, capabilityStepForTest{Verdict: "at-call", Reason: "TARGET_NOT_READABLE"}, true},
			{reader, capabilityStepForTest{Verdict: "denied", Code: "READ_ONLY_TOKEN", Message: refusal.Error}, false},
		} {
			t.Run(row.class.name, func(t *testing.T) {
				var answers, reads []string
				for _, replyTo := range replies {
					trace := &requestTrace{}
					request := row.class.request(t, http.MethodPost, capabilityChecksPath, capabilityRequest(row.class, "dispatch_comment", nil, map[string]any{"reply_to": replyTo}))
					response := rig.check.serve(request.WithContext(context.WithValue(request.Context(), requestTraceKey{}, trace)))
					if response.Code != http.StatusOK {
						t.Fatalf("the check of a reply naming only %s answered %d %s, want 200", replyTo, response.Code, response.Body)
					}
					requireNoStandIn(t, response)
					requireReplyOnEachRoute(t, "a reply naming only "+replyTo, decodeBody[capabilityAnswerForTest](t, response), row.want)
					lookedUp := slices.ContainsFunc(trace.read(), func(statement requestTraceStatement) bool {
						return strings.Contains(strings.ToLower(statement.sql), "from comments")
					})
					if lookedUp != row.looksItUp {
						t.Errorf("the check of a reply naming only %s reads the comment: %t, want %t", replyTo, lookedUp, row.looksItUp)
					}
					answers = append(answers, response.Body.String())
					read := rig.call.serve(row.class.request(t, http.MethodGet, "/api/v1/comments/"+replyTo, nil))
					if read.Code != http.StatusNotFound {
						t.Errorf("the command's read of the comment %s answered %d %s, want 404", replyTo, read.Code, read.Body)
					}
					reads = append(reads, read.Body.String())
				}
				if answers[0] != answers[1] || reads[0] != reads[1] {
					t.Errorf("the reply naming only the private comment answered %s, and the command's read %s; the one naming a missing comment %s and %s: want the same bytes",
						answers[0], reads[0], answers[1], reads[1])
				}
				for _, told := range []string{capabilityPrivateIssue, privateTestProject, "Private work"} {
					if strings.Contains(answers[0], told) {
						t.Errorf("the answer about a reply naming only the private comment tells %q: %s", told, answers[0])
					}
				}
			})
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
		{matrixIssueTwin, matrixCommentsIssue(matrixCommentedIssue), person, "A comment whose id begins as a document comment's does."},
	} {
		if err := fill.exec("comment "+comment.id, `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)`,
			comment.id, comment.issue, comment.author, comment.body); err != nil {
			return err
		}
	}
	for _, comment := range []struct{ id, body string }{
		{matrixDocumentComment, "A comment of the project document."},
		{matrixDocumentTwin, "A comment whose id begins as an issue comment's does."},
	} {
		if err := fill.exec("the document's comment "+comment.id, `insert into comments (id, artifact_id, author, body) values ($1::uuid, $2::uuid, $3::jsonb, $4)`,
			comment.id, projectDocument, person, comment.body); err != nil {
			return err
		}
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
	anchoredRoot, err := made("the anchored comment", fill.asPerson(t, http.MethodPost, anchorPath,
		map[string]any{"body": matrixAnchoredBody, "anchor": anchor(matrixAnchoredQuote)}))
	if err != nil {
		return err
	}
	if _, err := made("the reply in the anchored thread", fill.asPerson(t, http.MethodPost, anchorPath,
		map[string]any{"body": matrixAnchoredReplyBody, "reply_to": anchoredRoot})); err != nil {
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
	if err := fill.exec("the drop of comments_one_owner", `alter table comments drop constraint if exists comments_one_owner`); err != nil {
		return err
	}
	if err := fill.exec("a later build's resolved comment", `
		insert into comments (id, author, body, resolved, resolved_by, resolved_at)
		values ($1::uuid, $2::jsonb, 'A comment of a later build.', true, $2::jsonb, now())`,
		matrixOwnerlessComment, person); err != nil {
		return err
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

func matrixAuthorWant(author []string) func(credentialClass) matrixWant {
	byClass := map[string]matrixWant{}
	for _, class := range author {
		byClass[class] = wantAllowed()
	}
	return matrixIssuesWant(wantDenied("NOT_AUTHOR"), byClass)
}

var (
	matrixPersonWriters        = []string{"browser"}
	matrixBrokerSessionWriters = []string{"person-broker", "project-scoped", "box-sign-in"}
	matrixActingSessionWriters = []string{"writing-personal", "shared-agent", "service-token"}
)

var matrixWithheldBody = map[string]any{"body": "The prose the client never sends to a check."}

var matrixGoneAnchorAtCall = wantRuleAtCallAnswering("NOT_FOUND", http.StatusNotFound)

var matrixOwnerlessCommentWant = matrixIssuesWant(wantDenied("THREAD_FORBIDDEN"),
	map[string]matrixWant{"project-scoped": wantDenied("PROJECT_SCOPE")})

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
	{tool: "dispatch_comment", state: "reply-to-an-id-as-a-urn",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, policy: map[string]any{"reply_to": "urn:uuid:" + matrixPersonsComment}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(wantDenied("INVALID_COMMENT"), nil)},
	{tool: "dispatch_comment", state: "reply-to-an-id-in-quotes",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, policy: map[string]any{"reply_to": `"` + matrixPersonsComment + `"`}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(wantDenied("INVALID_COMMENT"), nil)},
	{tool: "dispatch_comment", state: "reply-to-an-id-in-braces",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, policy: map[string]any{"reply_to": "{" + matrixPersonsComment + "}"}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(wantAllowed(), nil)},
	{tool: "dispatch_comment", state: "reply-to-a-deleted-comment",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, policy: map[string]any{"reply_to": matrixDeletedComment}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(wantDenied("POST_DELETED"), nil)},
	{tool: "dispatch_comment", state: "reply-to-an-anchored-root",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixAnchorIssue)}, lookup: map[string]string{"reply_to": matrixAnchoredID}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(wantRuleAtCall("REQUEST_TOO_LARGE"), nil)},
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
		want: matrixIssuesWant(wantRuleAtCall("TURN_REQUIRES_ASK"), nil)},
	{tool: "dispatch_comment", state: "turn-on-a-reply-to-a-comment",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, policy: map[string]any{"reply_to": matrixPersonsComment, "turn": "agent"}, withheld: matrixWithheldBody,
		want: matrixIssuesWant(wantDenied("TURN_REQUIRES_ASK"), nil)},
	{tool: "dispatch_comment", state: "body-holding-an-ask-block",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)}, policy: map[string]any{"body": theDecisionBlock},
		want: matrixIssuesWant(wantDenied("DECISION_BLOCK_IN_BODY"), nil)},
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
		want: matrixIssuesWant(wantOwnerAtCall("ARTIFACT_LINKED"), nil), delegated: new(wantOwnerAtCall("DELEGATION_ONLY_TOKEN"))},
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
		want: matrixIssuesWant(wantRuleAtCall("INVALID_ANCHOR"), nil)},
	{tool: "dispatch_comment", state: "anchored-to-no-document",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixAnchorIssue)}, policy: map[string]any{"quote": "Matrix anchors", "artifact": "matrix-no-such-document"},
		withheld: matrixWithheldBody, want: matrixIssuesWant(wantTargetNotReadable(), nil)},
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
	{tool: "dispatch_comment", state: "reply-to-an-ask-with-its-id-in-quotes",
		targets:  map[string]string{"issue": matrixCommentsIssue(matrixCommentedIssue)},
		lookup:   map[string]string{"reply_to_ask": `select '"' || id || '"' from (` + matrixAskID + `) asked`},
		withheld: matrixWithheldBody, want: matrixIssuesWant(wantDenied("ASK_ID_INPUT"), nil)},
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
		withheld: matrixWithheldBody, want: matrixIssuesWant(wantRuleAtCall("INVALID_ANCHOR"), nil), delegated: new(wantRuleAtCall("DELEGATION_ONLY_TOKEN"))},

	{tool: "dispatch_suggest", state: "a-quote-of-the-issues-document",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixAnchorIssue)}, lookup: map[string]string{"artifact": matrixIssueDocumentID},
		policy: map[string]any{"quote": matrixPendingQuote, "replace_with": "A sentence the matrix suggests."},
		want:   matrixIssuesWant(wantRuleAtCall("TARGET_NOT_FOUND"), nil)},
	{tool: "dispatch_suggest", state: "a-quote-of-the-project-document",
		lookup: map[string]string{"artifact": matrixProjectDocumentID},
		policy: map[string]any{"quote": "A note the matrix comments on.", "replace_with": "A note the matrix suggests."},
		want:   matrixIssuesWant(wantRuleAtCall("TARGET_NOT_FOUND"), nil)},
	{tool: "dispatch_suggest", state: "with-no-quote",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixAnchorIssue)}, lookup: map[string]string{"artifact": matrixIssueDocumentID},
		policy: map[string]any{"replace_with": "A sentence the matrix suggests."}, withheld: map[string]any{"quote": matrixPendingQuote},
		want: matrixIssuesWant(wantRuleAtCall("INVALID_ANCHOR"), nil)},
	{tool: "dispatch_suggest", state: "with-no-replacement-on-a-closed-issue",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixClosedCommentIssue)},
		policy:  map[string]any{"quote": "A sentence of a closed issue."}, withheld: map[string]any{"replace_with": "A sentence the matrix suggests."},
		want: matrixIssuesWant(wantDenied("ISSUE_CLOSED"), nil)},
	{tool: "dispatch_suggest", state: "on-a-closed-issue",
		targets: map[string]string{"issue": matrixCommentsIssue(matrixClosedCommentIssue)},
		policy:  map[string]any{"quote": "A sentence of a closed issue.", "replace_with": "A sentence the matrix suggests."},
		want:    matrixIssuesWant(wantDenied("ISSUE_CLOSED"), nil)},
	{tool: "dispatch_suggest", state: "in-the-delegated-project",
		targets: map[string]string{"issue": capabilityTitled},
		policy:  map[string]any{"quote": "A sentence no document of the issue holds.", "replace_with": "A sentence the matrix suggests."},
		want:    matrixIssuesWant(wantRuleAtCall("INVALID_ANCHOR"), nil)},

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
	{tool: "dispatch_edit_comment", state: "reply-in-an-anchored-thread",
		lookup: map[string]string{"comment": matrixAnchoredReplyID}, withheld: matrixWithheldBody,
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
	{tool: "dispatch_edit_comment", state: "ownerless-comment",
		targets: map[string]string{"comment": matrixOwnerlessComment}, withheld: matrixWithheldBody,
		want: matrixOwnerlessCommentWant},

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
	{tool: "dispatch_delete_comment", state: "private-comment",
		targets: map[string]string{"comment": capabilityPrivateComment},
		want:    matrixIssuesWant(wantTargetHidden(), map[string]matrixWant{"browser": wantAllowed(), "project-scoped": wantDenied("PROJECT_SCOPE")})},
	{tool: "dispatch_delete_comment", state: "ownerless-comment",
		targets: map[string]string{"comment": matrixOwnerlessComment},
		want:    matrixOwnerlessCommentWant},

	{tool: "dispatch_resolve_comment", state: "open-comment",
		targets: map[string]string{"comment": matrixOpenComment},
		want:    matrixIssuesWant(wantAllowed(), nil)},
	{tool: "dispatch_resolve_comment", state: "private-comment",
		targets: map[string]string{"comment": capabilityPrivateComment},
		want:    matrixIssuesWant(wantTargetHidden(), map[string]matrixWant{"browser": wantAllowed(), "project-scoped": wantDenied("PROJECT_SCOPE")})},
	{tool: "dispatch_resolve_comment", state: "anchored-comment",
		lookup: map[string]string{"comment": matrixAnchoredID},
		want:   matrixIssuesWant(wantRuleAtCall("REQUEST_TOO_LARGE"), nil)},
	{tool: "dispatch_resolve_comment", state: "reply-in-an-anchored-thread",
		lookup: map[string]string{"comment": matrixAnchoredReplyID},
		want:   matrixIssuesWant(wantAllowed(), nil)},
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
	{tool: "dispatch_resolve_comment", state: "ownerless-comment",
		targets: map[string]string{"comment": matrixOwnerlessComment},
		want:    matrixOwnerlessCommentWant},
}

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
