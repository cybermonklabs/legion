package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	matrixAsks        = "MXASK"
	matrixAsksPrivate = "MXASKP"
)

const (
	matrixAskedIssue = iota + 1
	matrixAskClosedIssue
	matrixAskHolder
)

func matrixAskIssue(number int) string {
	return matrixAsks + "-" + strconv.Itoa(number)
}

const matrixAskQuoted = "A passage the matrix quotes."

const (
	matrixAskReword         = "Which wording does the matrix reword?"
	matrixAskEditActor      = "Which edit names another session?"
	matrixAskAnswered       = "Which answer did the matrix give?"
	matrixAskResolveOpen    = "Which ask does the matrix resolve?"
	matrixAskResolveActor   = "Which resolve names another session?"
	matrixAskResolveBlank   = "Which resolve gives a blank reason?"
	matrixAskRepeated       = "Which resolve does its setter repeat?"
	matrixAskReasonLeftOut  = "Which resolve leaves its reason out?"
	matrixAskFollow         = "Which ask does the session follow?"
	matrixAskFollowActor    = "Which follow names another session?"
	matrixAskFollowed       = "Which ask does the session unfollow?"
	matrixAskNotFollowed    = "Which ask does the session not follow?"
	matrixAskUnfollowActor  = "Which unfollow names another session?"
	matrixAskOnClosed       = "Which ask stands on the closed issue?"
	matrixAskOnDeleted      = "Which ask stands on the deleted document?"
	matrixAskOnPrivate      = "Which ask stands on the private project?"
	matrixAskBlockNoPlace   = "Which ask names a block no document holds?"
	matrixAskRewordSession  = "Which question by another session does the pod reword?"
	matrixAskResolveSession = "Which question by another session does the person resolve?"
)

const matrixAskNearBound = "Near the bound: "

const matrixAskResolvedReason = "The matrix settled this elsewhere."

const (
	matrixAskResolvedThenClosed  = "Which ask did its setter resolve before its issue closed?"
	matrixAskResolvedThenDeleted = "Which ask did its setter resolve before its document went?"
)

const matrixAskBlockID = "matrix-resolved-block"

const matrixAskUnplacedBlockID = "matrix-unplaced-block"

const (
	matrixAskedDocument      = "matrix-asked.md"
	matrixAskDeletedDocument = "matrix-deleted.md"
)

func matrixAskBy(question string) map[string]string {
	return map[string]string{"ask": "select id::text from asks where question = '" + question + "'"}
}

func matrixAskedArtifact(name string) map[string]string {
	return map[string]string{"artifact": "select id::text from artifacts where project_key = '" + matrixAsks + "' and issue_key is null and name = '" + name + "'"}
}

var (
	matrixAskApproval = map[string]string{"ask": "select id::text from asks where kind = 'approval' and issue_key = '" + matrixAskIssue(matrixAskHolder) + "'"}
	matrixAskBounded  = map[string]string{"ask": "select id::text from asks where question like '" + matrixAskNearBound + "%'"}
	matrixAskedSpec   = map[string]string{"artifact": "select id::text from artifacts where issue_key = '" + matrixAskIssue(matrixAskedIssue) + "' and is_primary"}
	matrixAskOfBlock  = map[string]string{"ask": "select id::text from asks where block_id = '" + matrixAskBlockID + "'"}
)

var _ = registerCapabilityMatrixFamily(capabilityMatrixFamily{
	name:    "asks",
	private: matrixAsksPrivate,
	public:  matrixAsks,
	fill:    fillCapabilityMatrixAsks,
	cases:   capabilityMatrixAsksCases,
	tests:   []func(*testing.T){TestCapabilityMatrixAsks1, TestCapabilityMatrixAsks2, TestCapabilityMatrixAsks3, TestCapabilityMatrixAsks4},
	unreadableTests: []func(*testing.T){
		TestARowItsCallerMayNotReadAnswersAsAnIDNoRowHoldsInEachMatrixStateOfAsks1,
		TestARowItsCallerMayNotReadAnswersAsAnIDNoRowHoldsInEachMatrixStateOfAsks2,
		TestARowItsCallerMayNotReadAnswersAsAnIDNoRowHoldsInEachMatrixStateOfAsks3,
	},
})

func TestCapabilityMatrixAsks1(t *testing.T) {
	fillCapabilityMatrixAlone(t, "asks")
	t.Parallel()
	runCapabilityMatrix(t, "asks")
}

func TestCapabilityMatrixAsks2(t *testing.T) {
	fillCapabilityMatrixAlone(t, "asks")
	t.Parallel()
	runCapabilityMatrix(t, "asks")
}

func TestCapabilityMatrixAsks3(t *testing.T) {
	fillCapabilityMatrixAlone(t, "asks")
	t.Parallel()
	runCapabilityMatrix(t, "asks")
}

func TestCapabilityMatrixAsks4(t *testing.T) {
	fillCapabilityMatrixAlone(t, "asks")
	t.Parallel()
	runCapabilityMatrix(t, "asks")
}

func TestCapabilityAskEditsAndClosesKeepTheRecordedActor(t *testing.T) {
	fillCapabilityMatrixAlone(t, "asks")
	t.Parallel()
	family := capabilityMatrixFamilies["asks"]
	for _, writer := range []struct {
		class string
		want  model.Actor
	}{
		{"person-pod", model.Actor{Kind: "session", ID: brokerTestSession}},
		{"person-broker", model.Actor{Kind: "user", ID: brokerTestPerson}},
	} {
		t.Run(writer.class, func(t *testing.T) {
			rig := newCapabilityMatrixRig(t, family, writer.class)
			askID := func(question string) string {
				t.Helper()
				var id string
				if err := rig.check.database.Pool.QueryRow(t.Context(), `select id::text from asks where question = $1`, question).Scan(&id); err != nil {
					t.Fatalf("read the ask %q: %v", question, err)
				}
				return id
			}
			requireActor := func(what string, actor model.Actor) {
				t.Helper()
				if actor.Kind != writer.want.Kind || actor.ID != writer.want.ID {
					t.Errorf("%s names %s:%s, want %s:%s", what, actor.Kind, actor.ID, writer.want.Kind, writer.want.ID)
				}
				if writer.want.Kind == "user" && (actor.Act == nil || actor.Act.Session != brokerTestSession) {
					t.Errorf("%s has acting session %+v, want %s", what, actor.Act, brokerTestSession)
				}
			}
			reworded := askID(matrixAskRewordSession)
			targets := map[string]string{"ask": reworded}
			policy := map[string]any{"question": "The credential rewords another session's question."}
			step := oneStep(t, "the reword", rig.ask(t, rig.class, "dispatch_edit_ask", targets, policy).answer)
			if step.Verdict != "allowed" {
				t.Fatalf("the reword answered %+v, want allowed", step)
			}
			requirePairedWithCall(t, "the reword", step, rig.makeCall(t, rig.class, "dispatch_edit_ask", callArguments(targets, policy), nil))
			requireActor("ask.edited", latestAskEventActor(t, rig.call.database, reworded, "ask.edited"))

			resolved := askID(matrixAskResolveSession)
			targets = map[string]string{"ask": resolved}
			policy = map[string]any{"kind": "resolved", "reason": "The credential settles another session's question."}
			step = oneStep(t, "the close", rig.ask(t, rig.class, "dispatch_resolve_ask", targets, policy).answer)
			if step.Verdict != "allowed" {
				t.Fatalf("the close answered %+v, want allowed", step)
			}
			for range 2 {
				requirePairedWithCall(t, "the close and its repeat", step, rig.makeCall(t, rig.class, "dispatch_resolve_ask", callArguments(targets, policy), nil))
			}
			requireActor("the stored resolution", storedAskResolution(t, rig.call.database, resolved).Actor)
			requireActor("ask.resolved", latestAskEventActor(t, rig.call.database, resolved, "ask.resolved"))
			asClass := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				rig.call.handler.ServeHTTP(w, rig.class.request(t, r.Method, r.URL.RequestURI(), nil))
			})
			if count := askEventCounts(t, asClass, matrixAskIssue(matrixAskHolder), resolved)["ask.resolved"]; count != 1 {
				t.Errorf("the repeated close stored %d ask.resolved events, want one", count)
			}
		})
	}
	t.Run("a-hidden-v1-ask-is-read-before-person-promotion", func(t *testing.T) {
		rig := newCapabilityMatrixRig(t, family, "person-broker")
		var id string
		if err := rig.call.database.Pool.QueryRow(t.Context(), `select id::text from asks where question = $1`, matrixAskOnPrivate).Scan(&id); err != nil {
			t.Fatal(err)
		}
		close := func(id string) *httptest.ResponseRecorder {
			return rig.call.serve(rig.class.request(t, http.MethodPost, "/api/v1/asks/"+id+"/resolve",
				map[string]any{"kind": "resolved", "reason": "A hidden question cannot be closed."}))
		}
		hidden, missing := close(id), close(capabilityMissingID)
		if hidden.Code != http.StatusNotFound || hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() {
			t.Errorf("the hidden ask answered %d %s and the missing ask %d %s, want the same 404",
				hidden.Code, hidden.Body, missing.Code, missing.Body)
		}
		requireAskState(t, rig.call.database, "after the hidden close", id, "open")
	})
}

func fillCapabilityMatrixAsks(t *testing.T, fill capabilityMatrixFill) error {
	for _, project := range []string{matrixAsks, matrixAsksPrivate} {
		requireTaken(t, "create project "+project, fill.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}), http.StatusCreated)
	}
	for number, issue := range []map[string]any{
		matrixAskedIssue:     {"title": "The issue the matrix opens asks on", "spec": "# Asked\n\n" + matrixAskQuoted + "\n"},
		matrixAskClosedIssue: {"title": "The issue the matrix closes over an ask"},
		matrixAskHolder:      {"title": "The issue whose asks the matrix edits, resolves and follows"},
	} {
		if number == 0 {
			continue
		}
		issue["project"], issue["force"] = matrixAsks, true
		if created := createdIssue(t, "file "+matrixAskIssue(number), fill.asPerson(t, http.MethodPost, "/api/v1/issues", issue)); created.Key != matrixAskIssue(number) {
			return fmt.Errorf("filed %s, want %s", created.Key, matrixAskIssue(number))
		}
	}
	privateIssue := createdIssue(t, "file the private issue", fill.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": matrixAsksPrivate, "title": "The private issue an ask stands on", "force": true,
	}))
	open := func(path, question string) string {
		t.Helper()
		opened := fill.asPerson(t, http.MethodPost, path, map[string]any{"question": question})
		requireTaken(t, "open "+question, opened, http.StatusCreated)
		return decodeBody[model.Ask](t, opened).ID
	}
	asks := map[string]string{}
	for _, question := range []string{
		matrixAskReword, matrixAskEditActor, matrixAskAnswered, matrixAskResolveOpen, matrixAskResolveActor,
		matrixAskResolveBlank, matrixAskRepeated, matrixAskReasonLeftOut, matrixAskFollow, matrixAskFollowActor,
		matrixAskFollowed, matrixAskNotFollowed, matrixAskUnfollowActor, matrixAskBlockNoPlace,
	} {
		asks[question] = open("/api/v1/issues/"+matrixAskIssue(matrixAskHolder)+"/asks", question)
	}
	for _, question := range []string{matrixAskRewordSession, matrixAskResolveSession} {
		opened := sessionRequest(t, fill.handler, http.MethodPost, "/api/v1/issues/"+matrixAskIssue(matrixAskHolder)+"/asks", map[string]any{
			"question": question, "actor": map[string]any{"kind": "session", "id": "matrix-question-author"},
		})
		requireTaken(t, "open "+question+" as another session", opened, http.StatusCreated)
	}
	open("/api/v1/issues/"+matrixAskIssue(matrixAskClosedIssue)+"/asks", matrixAskOnClosed)
	open("/api/v1/issues/"+privateIssue.Key+"/asks", matrixAskOnPrivate)
	resolveFirst := func(id string) {
		t.Helper()
		requireTaken(t, "resolve the ask before its owner went", fill.asPerson(t, http.MethodPost, "/api/v1/asks/"+id+"/resolve", map[string]any{
			"kind": "resolved", "reason": matrixAskResolvedReason,
		}), http.StatusOK)
	}
	resolveFirst(open("/api/v1/issues/"+matrixAskIssue(matrixAskClosedIssue)+"/asks", matrixAskResolvedThenClosed))
	requireTaken(t, "open the ask near the combined wording bound", fill.asPerson(t, http.MethodPost, "/api/v1/issues/"+matrixAskIssue(matrixAskHolder)+"/asks", map[string]any{
		"question": matrixAskNearBound,
		"options": []map[string]string{{
			"label": "Keep", "description": strings.Repeat("w", contracts.DispatchEventBodyMax-10-len(matrixAskNearBound)-len("Keep")),
		}},
	}), http.StatusCreated)
	requireTaken(t, "answer "+matrixAskAnswered, fill.asPerson(t, http.MethodPost, "/api/v1/asks/"+asks[matrixAskAnswered]+"/answer", map[string]any{
		"text": "The matrix answers it.", "expected_edited_at": nil,
	}), http.StatusOK)
	for _, question := range []string{matrixAskRepeated, matrixAskReasonLeftOut} {
		requireTaken(t, "resolve "+question, fill.asPerson(t, http.MethodPost, "/api/v1/asks/"+asks[question]+"/resolve", map[string]any{
			"kind": "resolved", "reason": matrixAskResolvedReason,
		}), http.StatusOK)
	}
	requireTaken(t, "follow "+matrixAskFollowed, fill.asPerson(t, http.MethodPut, "/api/v1/asks/"+asks[matrixAskFollowed]+"/followers/"+brokerTestSession, nil), http.StatusNoContent)
	if err := fill.exec("the block id of "+matrixAskBlockNoPlace, `update asks set block_id = $2 where id = $1::uuid`,
		asks[matrixAskBlockNoPlace], matrixAskUnplacedBlockID); err != nil {
		return err
	}
	approved := createIssueDocument(t, fill.handler, matrixAskIssue(matrixAskHolder), "matrix-approval.md", "# Approval\n\nA passage the person approves.\n")
	requestApproval(t, fill.handler, approved.ID)
	createProjectDocument(t, fill.handler, matrixAsks, matrixAskedDocument, "# Asked\n\nA document the matrix asks on.\n")
	deleted := createProjectDocument(t, fill.handler, matrixAsks, matrixAskDeletedDocument, "# Deleted\n\nA document an earlier build deleted.\n")
	open("/api/v1/artifacts/"+deleted.ID+"/asks", matrixAskOnDeleted)
	resolveFirst(open("/api/v1/artifacts/"+deleted.ID+"/asks", matrixAskResolvedThenDeleted))
	markDeleted(t, fill.database, deleted.ID, 1)
	var holderSpec string
	if err := fill.database.Pool.QueryRow(fill.ctx, `select id::text from artifacts where issue_key = $1 and is_primary`, matrixAskIssue(matrixAskHolder)).Scan(&holderSpec); err != nil {
		return err
	}
	requireTaken(t, "write the block ask", fill.asPerson(t, http.MethodPost, "/api/v1/artifacts/"+holderSpec+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": ":::ask{#" + matrixAskBlockID + "}\nWhich block ask does the matrix resolve?\n\n- Yes: Settled\n- No: Open\n:::\n"}},
	}), http.StatusOK)
	testwait.Until(t, "the settlement to index the matrix's block ask", func() (int, bool) {
		var indexed int
		err := fill.database.Pool.QueryRow(fill.ctx, `select count(*) from asks where block_id = $1`, matrixAskBlockID).Scan(&indexed)
		return indexed, err == nil && indexed == 1
	})
	requireTaken(t, "close "+matrixAskIssue(matrixAskClosedIssue), fill.asPerson(t, http.MethodPatch, "/api/v1/issues/"+matrixAskIssue(matrixAskClosedIssue), map[string]any{"status": "done"}), http.StatusOK)
	tx, err := fill.database.Pool.Begin(fill.ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(fill.ctx) }()
	by := model.Actor{Kind: "user", ID: brokerTestPerson}
	if _, _, err := access.SetOwner(fill.ctx, tx, fill.deps.Events, matrixAsksPrivate, brokerTestPerson, by); err != nil {
		return err
	}
	if _, _, err := access.SetVisibility(fill.ctx, tx, fill.deps.Events, matrixAsksPrivate, model.ProjectPrivate, by); err != nil {
		return err
	}
	if err := tx.Commit(fill.ctx); err != nil {
		return err
	}
	for _, each := range capabilityMatrixAsksCases {
		for name, statement := range each.lookup {
			var id string
			if err := fill.database.Pool.QueryRow(fill.ctx, statement).Scan(&id); err != nil {
				return fmt.Errorf("the lookup of %s/%s's %s: %w", each.tool, each.state, name, err)
			}
		}
	}
	return nil
}

func matrixAskFollowWant(writer matrixWant, byClass map[string]matrixWant) func(credentialClass) matrixWant {
	want := matrixIssuesWant(writer, byClass)
	return func(class credentialClass) matrixWant {
		if class.session == "" {
			return wantGap("ROUTE_NOT_CHOSEN")
		}
		return want(class)
	}
}

var (
	matrixFollowDottedSession = capabilityMatrixCase{tool: "dispatch_follow", state: "session-of-no-literal-token",
		lookup: matrixAskBy(matrixAskFollow), want: matrixAskFollowWant(wantDenied("FOLLOWER_INPUT"), nil)}
	matrixUnfollowBlankSession = capabilityMatrixCase{tool: "dispatch_unfollow", state: "session-blank-once-trimmed",
		lookup: matrixAskBy(matrixAskFollowed), want: matrixAskFollowWant(wantDenied("FOLLOWER_INPUT"), nil)}
)

func TestCapabilityFollowerSessionIsJudgedAsItsCall(t *testing.T) {
	fillCapabilityMatrixAlone(t, "asks")
	t.Parallel()
	for _, each := range []struct {
		session string
		state   capabilityMatrixCase
	}{{"ses_matrix.dotted", matrixFollowDottedSession}, {" ", matrixUnfollowBlankSession}} {
		t.Run(each.state.state, func(t *testing.T) {
			t.Parallel()
			matrix := newCapabilityMatrixRig(t, capabilityMatrixFamilies["asks"], "person-broker")
			caller := newBrokerCaller(t)
			answer := personScopedTokenAnswer(caller.jkt)
			answer.Session = each.session
			for _, twin := range []*brokerTokenRig{matrix.check, matrix.call} {
				twin.broker.Says("odd-session", answer)
			}
			matrix.class = credentialClass{name: "odd-session", session: each.session, request: func(t *testing.T, method, path string, body any) *http.Request {
				return caller.presenting(t, method, path, "odd-session", body)
			}}
			matrix.run(t, each.state)
		})
	}
}

var matrixAskNotAuthor = map[string]matrixWant{
	"project-scoped": wantDenied("NOT_AUTHOR"), "shared-agent": wantDenied("NOT_AUTHOR"), "service-token": wantDenied("NOT_AUTHOR"),
}

var matrixAskPodDecision = wantDenied("PERSON_POD_TOKEN")

var matrixAskOtherSession = map[string]matrixWant{
	"person-broker": wantDenied("ACTOR_SESSION_MISMATCH"), "project-scoped": wantDenied("ACTOR_SESSION_MISMATCH"),
	"box-sign-in":  wantDenied("ACTOR_SESSION_MISMATCH"),
	"shared-agent": wantDenied("NOT_AUTHOR"), "service-token": wantDenied("NOT_AUTHOR"),
}

var matrixAskPrivate = map[string]matrixWant{
	"browser": wantAllowed(), "project-scoped": wantDenied("PROJECT_SCOPE"),
}

var capabilityMatrixAsksCases = []capabilityMatrixCase{
	{tool: "dispatch_ask", state: "open",
		targets: map[string]string{"issue": matrixAskIssue(matrixAskedIssue)}, policy: map[string]any{"question": "Which way does the matrix go?"},
		want: matrixIssuesWant(wantAllowed(), nil)},
	{tool: "dispatch_ask", state: "question-at-the-input-bound",
		targets: map[string]string{"issue": matrixAskIssue(matrixAskedIssue)}, policy: map[string]any{"question": strings.Repeat("x", 998) + "\U0001F600"},
		want: matrixIssuesWant(wantAllowed(), nil)},
	{tool: "dispatch_ask", state: "question-past-the-input-bound",
		targets: map[string]string{"issue": matrixAskIssue(matrixAskedIssue)}, policy: map[string]any{"question": strings.Repeat("x", 999) + "\U0001F600"},
		want:       matrixIssuesWant(wantDenied("CAP_EXCEEDED"), nil),
		restricted: matrixBodyBeforeTheTarget("CAP_EXCEEDED")},
	{tool: "dispatch_ask", state: "raw-question-past-the-input-bound",
		targets: map[string]string{"issue": matrixAskIssue(matrixAskedIssue)}, policy: map[string]any{"question": strings.Repeat("\r\n", 500) + "x"},
		want:       matrixIssuesWant(wantDenied("CAP_EXCEEDED"), nil),
		restricted: matrixBodyBeforeTheTarget("CAP_EXCEEDED")},
	{tool: "dispatch_ask", state: "on-a-closed-issue",
		targets: map[string]string{"issue": matrixAskIssue(matrixAskClosedIssue)}, policy: map[string]any{"question": "Does a closed issue take a question?"},
		want: matrixIssuesWant(wantDenied("ISSUE_CLOSED"), nil)},
	{tool: "dispatch_ask", state: "anchor-of-an-empty-quote",
		targets: map[string]string{"issue": matrixAskIssue(matrixAskedIssue)},
		policy:  map[string]any{"question": "Which passage is this?", "anchor": map[string]any{"artifact": "spec", "quote": ""}},
		want:    matrixIssuesWant(wantDenied("INVALID_ANCHOR"), nil)},
	{tool: "dispatch_ask", state: "anchored",
		targets: map[string]string{"issue": matrixAskIssue(matrixAskedIssue)},
		policy:  map[string]any{"question": "Does this passage hold?", "anchor": map[string]any{"artifact": "spec", "quote": matrixAskQuoted}},
		want:    matrixIssuesWant(wantRuleAtCall("TARGET_NOT_FOUND"), nil)},
	{tool: "dispatch_ask", state: "artifact-of-the-anchored-document",
		targets: map[string]string{"issue": matrixAskIssue(matrixAskedIssue)},
		policy: map[string]any{"question": "Does the spec's passage hold?", "artifact": "spec",
			"anchor": map[string]any{"artifact": "matrix-no-such-document", "quote": matrixAskQuoted}},
		want: matrixIssuesWant(wantRuleAtCall("TARGET_NOT_FOUND"), nil)},
	{tool: "dispatch_ask", state: "artifact-of-no-document",
		targets: map[string]string{"issue": matrixAskIssue(matrixAskedIssue)},
		policy: map[string]any{"question": "Which document holds this passage?", "artifact": "matrix-no-such-document",
			"anchor": map[string]any{"artifact": "spec", "quote": matrixAskQuoted}},
		want: matrixIssuesWant(wantTargetNotReadable(), nil)},
	{tool: "dispatch_ask", state: "actor-of-another-session",
		targets: map[string]string{"issue": matrixAskIssue(matrixAskedIssue)}, policy: map[string]any{"question": "Who asks this?", "actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixIssuesWant(wantAllowed(), matrixProvingSession)},
	{tool: "dispatch_ask", state: "on-a-project-document",
		lookup: matrixAskedArtifact(matrixAskedDocument), policy: map[string]any{"question": "Which way does the document go?"},
		want: matrixIssuesWant(wantAllowed(), nil)},
	{tool: "dispatch_ask", state: "anchor-of-another-document",
		lookup: matrixAskedArtifact(matrixAskedDocument),
		policy: map[string]any{"question": "Which passage of the other document?", "anchor": map[string]any{"artifact": "matrix-another-document", "quote": "A passage"}},
		want:   matrixIssuesWant(wantRuleAtCall("TARGET_NOT_FOUND"), nil)},
	{tool: "dispatch_ask", state: "on-an-issue-document",
		lookup: matrixAskedSpec, policy: map[string]any{"question": "Which way does the issue's spec go?"},
		want: matrixIssuesWant(wantOwnerAtCall("ARTIFACT_LINKED"), nil)},
	{tool: "dispatch_ask", state: "on-a-deleted-document",
		lookup: matrixAskedArtifact(matrixAskDeletedDocument), policy: map[string]any{"question": "Does a deleted document take a question?"},
		want: matrixIssuesWant(wantDenied("ARTIFACT_DELETED"), nil)},
	{tool: "dispatch_ask", state: "on-a-private-project",
		targets: map[string]string{"issue": matrixAsksPrivate + "-1"}, policy: map[string]any{"question": "Which way does the private work go?"},
		want: matrixIssuesWant(wantTargetNotReadable(), matrixAskPrivate), unseen: &matrixUnseenTarget},

	{tool: "dispatch_edit_ask", state: "reword",
		lookup: matrixAskBy(matrixAskReword), policy: map[string]any{"question": "Which wording did the matrix reword?"},
		want: matrixIssuesWant(wantAllowed(), matrixAskNotAuthor)},
	{tool: "dispatch_edit_ask", state: "another-sessions-question",
		lookup: matrixAskBy(matrixAskRewordSession), policy: map[string]any{"question": "The pod reworded another session's question."},
		want: matrixIssuesWant(wantAllowed(), matrixAskNotAuthor)},
	{tool: "dispatch_edit_ask", state: "actor-of-another-session",
		lookup: matrixAskBy(matrixAskEditActor), policy: map[string]any{"urgency": "high", "actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixIssuesWant(wantAllowed(), matrixAskOtherSession)},
	{tool: "dispatch_edit_ask", state: "answered",
		lookup: matrixAskBy(matrixAskAnswered), policy: map[string]any{"urgency": "high"},
		want: matrixIssuesWant(wantDenied("ASK_NOT_OPEN"), nil)},
	{tool: "dispatch_edit_ask", state: "approval-request",
		lookup: matrixAskApproval, policy: map[string]any{"question": "Approve this other text?"},
		want: matrixIssuesWant(wantDenied("ASK_KIND_FIXED"), nil)},
	{tool: "dispatch_edit_ask", state: "on-a-closed-issue",
		lookup: matrixAskBy(matrixAskOnClosed), policy: map[string]any{"urgency": "high"},
		want: matrixIssuesWant(wantDenied("ISSUE_CLOSED"), nil)},
	{tool: "dispatch_edit_ask", state: "on-a-deleted-document",
		lookup: matrixAskBy(matrixAskOnDeleted), policy: map[string]any{"urgency": "high"},
		want: matrixIssuesWant(wantDenied("ARTIFACT_DELETED"), nil)},
	{tool: "dispatch_edit_ask", state: "wording-past-the-bound",
		lookup: matrixAskBounded, policy: map[string]any{"options": []any{map[string]any{
			"label": "Keep", "description": strings.Repeat("w", contracts.DispatchEventBodyMax+1-len(matrixAskNearBound)-len("Keep")),
		}}},
		want: matrixIssuesWant(wantDenied("CAP_EXCEEDED"), matrixAskNotAuthor)},

	{tool: "dispatch_edit_ask", state: "question-of-a-block-ask",
		lookup: matrixAskOfBlock, policy: map[string]any{"question": "Which block ask did the matrix reword?"},
		want: matrixIssuesWant(wantRuleAtCallAnswering("ASK_BLOCK_TEXT", http.StatusOK), matrixAskNotAuthor)},
	{tool: "dispatch_resolve_ask", state: "another-reason-left-out-on-a-closed-issue",
		lookup: matrixAskBy(matrixAskResolvedThenClosed), policy: map[string]any{"kind": "resolved"},
		withheld: map[string]any{"reason": "Another reason the matrix gives."},
		want: matrixIssuesWant(wantDenied("ISSUE_CLOSED"), map[string]matrixWant{
			"browser": wantRuleAtCall("ISSUE_CLOSED"), "person-broker": wantRuleAtCall("ISSUE_CLOSED"),
			"box-sign-in": wantRuleAtCall("ISSUE_CLOSED"), "writing-personal": wantRuleAtCall("ISSUE_CLOSED"),
		}), pod: new(wantDenied("ISSUE_CLOSED"))},
	{tool: "dispatch_resolve_ask", state: "another-reason-left-out-on-a-deleted-document",
		lookup: matrixAskBy(matrixAskResolvedThenDeleted), policy: map[string]any{"kind": "resolved"},
		withheld: map[string]any{"reason": "Another reason the matrix gives."},
		want: matrixIssuesWant(wantDenied("ARTIFACT_DELETED"), map[string]matrixWant{
			"browser": wantRuleAtCall("ARTIFACT_DELETED"), "person-broker": wantRuleAtCall("ARTIFACT_DELETED"),
			"box-sign-in": wantRuleAtCall("ARTIFACT_DELETED"), "writing-personal": wantRuleAtCall("ARTIFACT_DELETED"),
		}), pod: new(wantDenied("ARTIFACT_DELETED"))},

	{tool: "dispatch_resolve_ask", state: "same-reason-left-out-on-a-closed-issue",
		lookup: matrixAskBy(matrixAskResolvedThenClosed), policy: map[string]any{"kind": "resolved"},
		withheld: map[string]any{"reason": matrixAskResolvedReason},
		want: matrixIssuesWant(wantDenied("ISSUE_CLOSED"), map[string]matrixWant{
			"browser": wantRuleAtCallAnswering("ISSUE_CLOSED", http.StatusOK), "person-broker": wantRuleAtCallAnswering("ISSUE_CLOSED", http.StatusOK),
			"box-sign-in": wantRuleAtCallAnswering("ISSUE_CLOSED", http.StatusOK), "writing-personal": wantRuleAtCallAnswering("ISSUE_CLOSED", http.StatusOK),
		}), pod: new(wantDenied("ISSUE_CLOSED"))},
	{tool: "dispatch_resolve_ask", state: "same-reason-left-out-on-a-deleted-document",
		lookup: matrixAskBy(matrixAskResolvedThenDeleted), policy: map[string]any{"kind": "resolved"},
		withheld: map[string]any{"reason": matrixAskResolvedReason},
		want: matrixIssuesWant(wantDenied("ARTIFACT_DELETED"), map[string]matrixWant{
			"browser": wantRuleAtCallAnswering("ARTIFACT_DELETED", http.StatusOK), "person-broker": wantRuleAtCallAnswering("ARTIFACT_DELETED", http.StatusOK),
			"box-sign-in": wantRuleAtCallAnswering("ARTIFACT_DELETED", http.StatusOK), "writing-personal": wantRuleAtCallAnswering("ARTIFACT_DELETED", http.StatusOK),
		}), pod: new(wantDenied("ARTIFACT_DELETED"))},

	{tool: "dispatch_resolve_ask", state: "open",
		lookup: matrixAskBy(matrixAskResolveOpen), policy: map[string]any{"kind": "resolved", "reason": "The matrix settled it."},
		want: matrixIssuesWant(wantAllowed(), nil)},
	{tool: "dispatch_resolve_ask", state: "another-sessions-question",
		lookup: matrixAskBy(matrixAskResolveSession), policy: map[string]any{"kind": "resolved", "reason": "The person settled another session's question."},
		want: matrixIssuesWant(wantAllowed(), nil)},
	{tool: "dispatch_resolve_ask", state: "block-ask",
		lookup: matrixAskOfBlock, policy: map[string]any{"kind": "resolved", "reason": "The matrix settled the block."},
		want: matrixIssuesWant(wantRuleAtCall("REQUEST_TOO_LARGE"), nil)},
	{tool: "dispatch_resolve_ask", state: "block-id-with-no-block-document",
		lookup: matrixAskBy(matrixAskBlockNoPlace), policy: map[string]any{"kind": "resolved", "reason": "The matrix settled the unplaced block."},
		want: matrixIssuesWant(wantRuleAtCall("REQUEST_TOO_LARGE"), nil)},
	{tool: "dispatch_resolve_ask", state: "actor-of-another-session",
		lookup: matrixAskBy(matrixAskResolveActor), policy: map[string]any{"kind": "retracted", "reason": "Asked in error.", "actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixIssuesWant(wantAllowed(), matrixProvingSession)},
	{tool: "dispatch_resolve_ask", state: "blank-reason",
		lookup: matrixAskBy(matrixAskResolveBlank), policy: map[string]any{"kind": "resolved", "reason": "   "},
		want: matrixIssuesWant(wantDenied("INVALID_RESOLUTION"), nil)},
	{tool: "dispatch_resolve_ask", state: "setter-repeat",
		lookup: matrixAskBy(matrixAskRepeated), policy: map[string]any{"kind": "resolved", "reason": matrixAskResolvedReason},
		want: matrixIssuesWant(wantDenied("ASK_RESOLVED"), matrixPersonScoped), pod: new(wantDenied("ASK_RESOLVED"))},
	{tool: "dispatch_resolve_ask", state: "setter-reason-left-out",
		lookup: matrixAskBy(matrixAskReasonLeftOut), policy: map[string]any{"kind": "resolved"},
		withheld: map[string]any{"reason": "Another reason the matrix gives."},
		want: matrixIssuesWant(wantDenied("ASK_RESOLVED"), map[string]matrixWant{
			"browser": wantRuleAtCall("ASK_RESOLVED"), "person-broker": wantRuleAtCall("ASK_RESOLVED"),
			"box-sign-in": wantRuleAtCall("ASK_RESOLVED"), "writing-personal": wantRuleAtCall("ASK_RESOLVED"),
		}), pod: new(wantDenied("ASK_RESOLVED"))},
	{tool: "dispatch_resolve_ask", state: "approval-request-of-another-session",
		lookup: matrixAskApproval, policy: map[string]any{"kind": "retracted", "reason": "Asked for in error."},
		want: matrixIssuesWant(wantAllowed(), matrixAskNotAuthor), pod: &matrixAskPodDecision},
	{tool: "dispatch_resolve_ask", state: "on-a-closed-issue",
		lookup: matrixAskBy(matrixAskOnClosed), policy: map[string]any{"kind": "resolved", "reason": "The issue closed."},
		want: matrixIssuesWant(wantDenied("ISSUE_CLOSED"), nil)},
	{tool: "dispatch_resolve_ask", state: "on-a-deleted-document",
		lookup: matrixAskBy(matrixAskOnDeleted), policy: map[string]any{"kind": "resolved", "reason": "The document went."},
		want: matrixIssuesWant(wantDenied("ARTIFACT_DELETED"), nil)},
	{tool: "dispatch_resolve_ask", state: "on-a-private-project",
		lookup: matrixAskBy(matrixAskOnPrivate), policy: map[string]any{"kind": "resolved", "reason": "Settled in private."},
		want: matrixIssuesWant(wantTargetNotReadable(), matrixAskPrivate)},
	{tool: "dispatch_resolve_ask", state: "missing-ask",
		targets: map[string]string{"ask": capabilityMissingID}, policy: map[string]any{"kind": "resolved", "reason": "Settled where no ask stands."},
		want: matrixIssuesWant(wantTargetNotReadable(), matrixUnreadableTarget)},

	{tool: "dispatch_follow", state: "open",
		lookup: matrixAskBy(matrixAskFollow),
		want:   matrixAskFollowWant(wantAllowed(), nil)},
	{tool: "dispatch_follow", state: "actor-of-another-session",
		lookup: matrixAskBy(matrixAskFollowActor), policy: map[string]any{"actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixAskFollowWant(wantDenied("ACTOR_SESSION_MISMATCH"), nil)},
	{tool: "dispatch_follow", state: "missing-ask",
		targets: map[string]string{"ask": capabilityMissingID},
		want:    matrixAskFollowWant(wantTargetNotReadable(), matrixUnreadableTarget)},
	{tool: "dispatch_follow", state: "on-a-private-project",
		lookup: matrixAskBy(matrixAskOnPrivate),
		want:   matrixAskFollowWant(wantTargetNotReadable(), matrixAskPrivate)},

	{tool: "dispatch_unfollow", state: "followed",
		lookup: matrixAskBy(matrixAskFollowed),
		want:   matrixAskFollowWant(wantAllowed(), nil)},
	{tool: "dispatch_unfollow", state: "not-followed",
		lookup: matrixAskBy(matrixAskNotFollowed),
		want:   matrixAskFollowWant(wantDenied("FOLLOWER_NOT_FOUND"), nil)},
	{tool: "dispatch_unfollow", state: "actor-of-another-session",
		lookup: matrixAskBy(matrixAskUnfollowActor), policy: map[string]any{"actor": matrixOtherSession},
		added: map[string]any{"actor": matrixOtherSession},
		want:  matrixAskFollowWant(wantDenied("ACTOR_SESSION_MISMATCH"), nil)},
	{tool: "dispatch_unfollow", state: "missing-ask",
		targets: map[string]string{"ask": capabilityMissingID},
		want:    matrixAskFollowWant(wantTargetNotReadable(), matrixUnreadableTarget)},
	{tool: "dispatch_unfollow", state: "on-a-private-project",
		lookup: matrixAskBy(matrixAskOnPrivate),
		want:   matrixAskFollowWant(wantTargetNotReadable(), matrixAskPrivate)},
}
