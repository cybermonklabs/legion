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
})

func TestCapabilityMatrixAsks(t *testing.T) {
	t.Parallel()
	runCapabilityMatrix(t, "asks")
}

func TestCapabilityAskEditsAndClosesKeepTheRecordedActor(t *testing.T) {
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
			rig := newCapabilityMatrixRig(t, capabilityMatrixFixture(t), family, writer.class)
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
		rig := newCapabilityMatrixRig(t, capabilityMatrixFixture(t), family, "person-broker")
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
	t.Parallel()
	for _, each := range []struct {
		session string
		state   capabilityMatrixCase
	}{{"ses_matrix.dotted", matrixFollowDottedSession}, {" ", matrixUnfollowBlankSession}} {
		t.Run(each.state.state, func(t *testing.T) {
			t.Parallel()
			matrix := newCapabilityMatrixRig(t, capabilityMatrixFixture(t), capabilityMatrixFamilies["asks"], "person-broker")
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
		want: matrixIssuesWant(wantDenied("NOT_FOUND"), nil)},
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
		want:   matrixIssuesWant(wantDenied("INVALID_ANCHOR"), nil)},
	{tool: "dispatch_ask", state: "on-an-issue-document",
		lookup: matrixAskedSpec, policy: map[string]any{"question": "Which way does the issue's spec go?"},
		want: matrixIssuesWant(wantDenied("ARTIFACT_LINKED"), nil)},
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

var _ = capabilityMatrixStates{
	"api.sessionActorOf": {cases: []string{
		"dispatch_ask/actor-of-another-session", "dispatch_edit_ask/actor-of-another-session", "dispatch_resolve_ask/actor-of-another-session",
		"dispatch_follow/actor-of-another-session", "dispatch_unfollow/actor-of-another-session",
	}},
	"api.actSessionOf": {cases: []string{"dispatch_follow/actor-of-another-session", "dispatch_unfollow/actor-of-another-session"}},
	"PATCH /api/v2/asks/{id} api.actSessionOf": {noFixture: "a reword reaches it only for a credential holding the person scope, after requireActor's " +
		"sessionActorOf has refused a body naming another session than the one the credential proved, the one session actSessionOf refuses"},
	"PUT /api/v2/asks/{id}/state api.actSessionOf": {noFixture: "the resolve arm reaches it through askCloser's personWithAgent, whose act " +
		"names the session the credential proved, or none (personActor), since no planned step sends a session parameter; it refuses only " +
		"a body naming another session than that one, which requireActor's sessionActorOf has refused before askCloser runs"},
	"PATCH /api/v2/asks/{id} api.actingPersonOf":                         {noInput: "the going call sends no session parameter for actingPersonOf to hold to the credential's session"},
	"PUT /api/v2/asks/{id}/state api.actingPersonOf":                     {noInput: "the going call sends no session parameter for actingPersonOf to hold to the credential's session"},
	"PUT /api/v2/asks/{id}/followers/{session_id} api.actingPersonOf":    {noInput: "the going call sends no session parameter for actingPersonOf to hold to the credential's session"},
	"DELETE /api/v2/asks/{id}/followers/{session_id} api.actingPersonOf": {noInput: "the going call sends no session parameter for actingPersonOf to hold to the credential's session"},
	"PATCH /api/v2/asks/{id} api.routeScopeRefusal": {noInput: "dispatch_edit_ask declares no asked_of, the hand-on the person scope gates, " +
		"and a reword resolves the person only for a credential that holds that scope"},
	"PUT /api/v2/asks/{id}/state api.routeScopeRefusal": {noFixture: "the resolve arm reaches it through askCloser's personWithAgent and " +
		"actingPerson, which askCloser calls only for a credential that holds the person scope (actsAsPerson), the one scope it asks of " +
		"the credential there"},
	"PUT /api/v2/asks/{id}/followers/{session_id} api.routeScopeRefusal": {noFixture: "a follow resolves the person only for a credential " +
		"that holds the person scope (askFollowerActor)"},
	"DELETE /api/v2/asks/{id}/followers/{session_id} api.routeScopeRefusal": {noFixture: "an unfollow resolves the person only for a credential " +
		"that holds the person scope (askFollowerActor)"},
	"POST /api/v2/issues/{key}/asks api.allowedLogin":   {noInput: "dispatch_ask declares no asked_of, the login allowedLogin holds to a signed-in person"},
	"POST /api/v2/artifacts/{id}/asks api.allowedLogin": {noInput: "dispatch_ask declares no asked_of, the login allowedLogin holds to a signed-in person"},
	"PATCH /api/v2/asks/{id} api.allowedLogin":          {noInput: "dispatch_edit_ask declares no asked_of, the login allowedLogin holds to a signed-in person"},
	"POST /api/v2/issues/{key}/asks api.allowedProjectLogin": {noInput: "dispatch_ask declares no asked_of, the login allowedProjectLogin " +
		"holds to the people of the ask's project for a restricted member"},
	"POST /api/v2/artifacts/{id}/asks api.allowedProjectLogin": {noInput: "dispatch_ask declares no asked_of, the login allowedProjectLogin " +
		"holds to the people of the ask's project for a restricted member"},
	"PATCH /api/v2/asks/{id} api.allowedProjectLogin": {noInput: "dispatch_edit_ask declares no asked_of, the login allowedProjectLogin " +
		"holds to the people of the ask's project for a restricted member"},
	"POST /api/v2/issues/{key}/asks api.visiblePersonMentions": {noFixture: "openAsk sends it no explicit person mention, so it only " +
		"drops a question's mention of a person outside the project's people and refuses nothing"},
	"POST /api/v2/artifacts/{id}/asks api.visiblePersonMentions": {noFixture: "openAsk sends it no explicit person mention, so it only " +
		"drops a question's mention of a person outside the project's people and refuses nothing"},
	"PUT /api/v2/asks/{id}/state api.visiblePersonMentions": {noInput: "dispatch_resolve_ask sends state resolved or retracted, never " +
		"answered, and recordAnswer sends it no explicit person mention"},
	"PUT /api/v2/asks/{id}/state api.personMentionRefusal": {noInput: "dispatch_resolve_ask sends state resolved or retracted, never " +
		"answered, the arm whose recordAnswer queues the person mentions that reach it (queuePersonMentions)"},
	"api.artifactDeletedError": {cases: []string{
		"dispatch_ask/on-a-deleted-document", "dispatch_edit_ask/on-a-deleted-document", "dispatch_resolve_ask/on-a-deleted-document",
	}},
	"api.refuseClosed": {cases: []string{
		"dispatch_ask/on-a-closed-issue", "dispatch_edit_ask/on-a-closed-issue", "dispatch_resolve_ask/on-a-closed-issue",
	}},
	"api.refuseNoProjectDocument":                                {cases: []string{"dispatch_ask/on-an-issue-document"}},
	"api.server.anchorDocument":                                  {cases: []string{"dispatch_ask/anchor-of-an-empty-quote"}},
	"api.server.readAnchorArtifact":                              {cases: []string{"dispatch_ask/anchor-of-another-document"}},
	"POST /api/v2/issues/{key}/asks docs.ScanArtifact":           {cases: []string{"dispatch_ask/artifact-of-no-document"}},
	"api.rewordRefusal":                                          {cases: []string{"dispatch_edit_ask/reword", "dispatch_edit_ask/answered", "dispatch_edit_ask/approval-request"}},
	"api.handOnRefusal":                                          {noInput: "dispatch_edit_ask declares no asked_of, so its binding of PATCH /api/v2/asks/{id} never hands an ask on"},
	"api.validateAskInputLength":                                 {cases: []string{"dispatch_ask/question-past-the-input-bound", "dispatch_ask/raw-question-past-the-input-bound"}},
	"api.validateAskWording":                                     {cases: []string{"dispatch_edit_ask/wording-past-the-bound"}},
	"api.askStateRefusal":                                        {cases: []string{"dispatch_resolve_ask/setter-repeat", "dispatch_resolve_ask/setter-reason-left-out"}},
	"api.approvalCloseRefusal":                                   {cases: []string{"dispatch_resolve_ask/approval-request-of-another-session"}},
	"api.declineKindRefusal":                                     {noInput: "dispatch_resolve_ask sends state resolved or retracted, never declined"},
	"api.answerRefusal":                                          {noInput: "dispatch_resolve_ask sends state resolved or retracted, never answered"},
	"PUT /api/v2/asks/{id}/state api.approvalAnswerRefusal":      {noInput: "dispatch_resolve_ask sends state resolved or retracted, never answered"},
	"PUT /api/v2/asks/{id}/state api.personPodDecisionRefusal":   {noInput: "dispatch_resolve_ask sends state resolved or retracted, never answered or declined, the decisions a person's pod is refused there"},
	"PATCH /api/v2/asks/{id} api.personPodDecisionRefusal":       {noInput: "dispatch_edit_ask declares no asked_of, so its binding of PATCH /api/v2/asks/{id} never hands an ask on, the decision a person's pod is refused there"},
	"PUT /api/v2/asks/{id}/state api.approveOnlyAnswerRefusal":   {noInput: "dispatch_resolve_ask sends state resolved or retracted, never answered"},
	"PUT /api/v2/asks/{id}/state api.SpecForm.approvedSpecTexts": {noInput: "dispatch_resolve_ask sends state resolved or retracted, never the answer an approval request's review judges"},
	"PUT /api/v2/asks/{id}/state api.specFormMarkdown":           {noInput: "dispatch_resolve_ask sends state resolved or retracted, never the answer an approval request's review judges"},
	"PUT /api/v2/asks/{id}/state api.specFormResult.refusal":     {noInput: "dispatch_resolve_ask sends state resolved or retracted, never the answer an approval request's review judges"},
	"PUT /api/v2/asks/{id}/state api.specFormRefusal.heldFrom":   {noInput: "dispatch_resolve_ask sends state resolved or retracted, never the answer an approval request's review judges"},
	"PUT /api/v2/asks/{id}/state docs.ScanArtifact":              {noInput: "dispatch_resolve_ask sends state resolved or retracted, never the answer an approval request's review judges"},
	"POST /api/v2/artifacts/{id}/asks docs.ScanArtifact": {noFixture: "the anchor's document is read by the path's id, the project " +
		"document the handler reads first (documentOwnerForHandler), which answers 404 where no row holds it and refuses an issue's document " +
		"and a conversation's file, and the one statement that deletes a document, its removal, never takes a project document, so its row exists"},
	"refs.IssueDescendants": {noFixture: "its statement aggregates with no group by (select coalesce(array_agg(key order by key), '{}') " +
		"from descendants), which answers one row whatever the issues hold, so its Scan never answers pgx.ErrNoRows"},
	"api.server.loadAskOwnerAndScope": {noFixture: "the path's ask is read first, on the pool before the follow's transaction opens " +
		"(requireAskV2), which answers one no row holds 404 ASK_NOT_FOUND, and no statement of this server deletes an ask, so the " +
		"ask it reads exists"},
	"api.server.loadAskFor": {noFixture: "the path's ask is read first by the route's read check, which answers one no row holds " +
		"404 ASK_NOT_FOUND, and no statement of this server deletes an ask, so the ask it reads exists"},
	"PATCH /api/v2/asks/{id} docs.ScanAsk": {noFixture: "it reads the path's ask by its id (readAskForTransition, readTransitionAsk), " +
		"which the handler read first (requireReadAskV2), answering one no row holds 404 ASK_NOT_FOUND, and no statement of this server " +
		"deletes an ask, so its row exists"},
	"PUT /api/v2/asks/{id}/state docs.ScanAsk": {noFixture: "it reads the path's ask by its id (readAskForTransition, readTransitionAsk), " +
		"which the handler read first (requireReadAskV2), answering one no row holds 404 ASK_NOT_FOUND, and no statement of this server " +
		"deletes an ask, so its row exists"},
	"PUT /api/v2/asks/{id}/state versions.Text": {noFixture: "the judge reaches it through the at-call ledger commit (blockStateAtCall), " +
		"where the version write carries and moves approvals through docs.approvedVersion, whose callers hand it a version a read of the same " +
		"transaction found: NewestReview's newest review (carryApproval) and openApprovalAsk's requested version (moveApprovalAsk); a review and " +
		"an approval request name a version that stood when they were written, and only a document's removal deletes its versions, all at " +
		"once, refusing a document any review or approval request names (artifactIsUntouched), so the version row always exists and no state " +
		"makes the read find none"},
	"api.followerSessionOf": {cases: []string{"dispatch_follow/session-of-no-literal-token", "dispatch_unfollow/session-blank-once-trimmed"}},
	"api.followerRefusal": {noInput: "dispatch_follow and dispatch_unfollow fill {session_id} with the caller's own session (@session), " +
		"which a credential acting as that session follows itself"},
	"api.unfollowRefusal": {cases: []string{"dispatch_unfollow/not-followed"}},
}
