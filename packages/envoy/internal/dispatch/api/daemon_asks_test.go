package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const closedIssueDaemonToken = "closed-issue-daemon"

func daemonAskRig(t *testing.T, options testServerOptions) (*brokerTokenRig, *brokerCaller, string) {
	t.Helper()
	rig, caller := newBrokerTokenRigOn(t, options, serveDelegationForTest), newBrokerCaller(t)
	rig.broker.Says(closedIssueDaemonToken, liveDaemonToken(caller.jkt))
	issue := createInteractionIssue(t, rig.handler, brokerTestProject, "A check failed after closing", "# Spec\n\nThe check covers the public endpoint.")
	return rig, caller, issue.Key
}

func postDaemonAsk(t *testing.T, rig *brokerTokenRig, caller *brokerCaller, issue, key string) *httptest.ResponseRecorder {
	t.Helper()
	request := caller.presenting(t, http.MethodPost, "/api/v2/issues/"+issue+"/asks", closedIssueDaemonToken, map[string]any{
		"question": "Should we fix the failed check?",
		"options":  []map[string]string{{"label": "Fix it"}, {"label": "Not a defect"}},
		"urgency":  "high",
		"actor":    map[string]string{"kind": "session", "id": "legion-daemon:" + brokerTestProject},
	})
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	return rig.serve(request)
}

func requireDaemonAskCreated(t *testing.T, response *httptest.ResponseRecorder) askWriteV2 {
	t.Helper()
	if response.Code != http.StatusCreated {
		t.Fatalf("open daemon ask: status=%d body=%s, want 201", response.Code, response.Body.String())
	}
	ask := decodeBody[askWriteV2](t, response)
	if id, err := uuid.Parse(ask.ID); err != nil || id.Version() != 8 || id.Variant() != uuid.RFC4122 {
		t.Fatalf("daemon ask ID = %q, want a version 8 UUID for downstream event readers", ask.ID)
	}
	if ask.ID == "" || ask.OpenedEventID == 0 || ask.Author.Kind != "session" || !ask.Author.Proven || ask.Author.ID != "legion-daemon:"+brokerTestProject {
		t.Fatalf("opened ask = %+v, want id, opening event and proved daemon author", ask)
	}
	return ask
}

func TestTheIssueDaemonCannotOpenAnAnchoredAskOnAClosedIssue(t *testing.T) {
	t.Parallel()
	rig, caller, issue := daemonAskRig(t, testServerOptions{})
	path := "/api/v2/issues/" + issue + "/asks"
	body := map[string]any{
		"question": "Is this scope right?",
		"anchor":   map[string]string{"artifact": "spec", "quote": "public endpoint"},
	}
	opened := rig.serve(caller.presenting(t, http.MethodPost, path, closedIssueDaemonToken, body))
	if opened.Code != http.StatusCreated {
		t.Fatalf("an anchored ask on an open issue: status=%d body=%s, want 201", opened.Code, opened.Body.String())
	}
	ask := decodeBody[askWriteV2](t, opened)
	if ask.Anchor == nil || ask.Anchor.Quote != "public endpoint" {
		t.Fatalf("the open issue's ask has anchor %+v, want the quote about the endpoint", ask.Anchor)
	}
	closeIssue(t, rig.handler, issue)
	closed := rig.asPerson(t, http.MethodGet, "/api/v2/asks/"+ask.ID, nil)
	if closed.Code != http.StatusOK || decodeBody[askWriteV2](t, closed).State != "resolved" {
		t.Fatalf("the anchored ask after close: status=%d body=%s, want the usual withdrawal", closed.Code, closed.Body.String())
	}
	assertRefusedOnClosedIssue(t, "the daemon's anchored question", rig.serve(caller.presenting(t, http.MethodPost, path, closedIssueDaemonToken, body)))
	body["anchor"] = map[string]string{"artifact": "no-such-document", "quote": "public endpoint"}
	assertRefusedOnClosedIssue(t, "an anchored question before resolving its document", rig.serve(caller.presenting(t,
		http.MethodPost, path, closedIssueDaemonToken, body)))
	assertRefusedOnClosedIssue(t, "the daemon's question with a recipient override", rig.serve(caller.presenting(t, http.MethodPost, path, closedIssueDaemonToken, map[string]any{
		"question": "May I pick a recipient?", "asked_of": "bob",
	})))
}

func TestTheIssueDaemonMayAskOnAClosedIssue(t *testing.T) {
	t.Parallel()
	rig, caller, issue := daemonAskRig(t, testServerOptions{})
	priority := createTestPriority(t, rig.handler, map[string]any{"id": "daemon-ask-work", "title": "Daemon ask work"}, "alice")
	controlIssue := rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": brokerTestProject, "title": "An unrelated question", "assignee": "bob", "spec": "# Spec",
		"advances": []string{priority.ID},
	})
	if controlIssue.Code != http.StatusCreated {
		t.Fatalf("create control issue: status=%d body=%s", controlIssue.Code, controlIssue.Body.String())
	}
	controlKey := decodeBody[model.Issue](t, controlIssue).Key
	ordinary := seededID(t, rig, "ask", "/api/v1/issues/"+controlKey+"/asks", map[string]any{"question": "An ordinary open ask"})
	assigned := rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{
		"assignee": "bob", "advances": []string{priority.ID},
	})
	if assigned.Code != http.StatusOK {
		t.Fatalf("assign the issue: status=%d body=%s", assigned.Code, assigned.Body.String())
	}
	closeIssue(t, rig.handler, issue)
	response := postDaemonAsk(t, rig, caller, issue, "closed-check-42")
	assertCreatedOnClosedIssue(t, "the project's Legion daemon's question", response)
	ask := requireDaemonAskCreated(t, response)
	if ask.State != "open" || ask.Kind != "question" || ask.AskedOf != nil || ask.WaitingOnPerson != "bob" {
		t.Fatalf("opened ask = %+v, want an open question waiting on the issue assignee", ask)
	}
	if count := askEventCounts(t, rig.handler, issue, ask.ID)["ask.opened"]; count != 1 {
		t.Fatalf("ask.opened events for %s = %d, want 1", ask.ID, count)
	}
	inbox := func(path, present, absent string) {
		t.Helper()
		response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "bob")
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), present) ||
			(absent != "" && strings.Contains(response.Body.String(), absent)) {
			t.Fatalf("%s for Bob: status=%d body=%s, want ask %s and not %s", path, response.Code, response.Body.String(), present, absent)
		}
	}
	paths := []string{"/api/v1/inbox?assignee=me", "/api/v2/asks?waiting_on=me"}
	for _, path := range paths {
		inbox(path, ordinary, "")
	}
	assertVisibleAskCounts(t, rig, priority.ID, issue, controlKey, 1)
	// A writer that closes the issue without withdrawing its asks leaves an open row.
	if tag, err := rig.database.Pool.Exec(t.Context(), `update issues set status = 'done', closed_at = now() where key = $1`, controlKey); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("close control issue without withdrawing the ask: %v, rows=%d", err, tag.RowsAffected())
	}
	for _, path := range paths {
		inbox(path, ask.ID, ordinary)
	}
	assertVisibleAskCounts(t, rig, priority.ID, issue, controlKey, 0)
	waiting := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/me/asks/waiting-count", nil, "bob")
	if waiting.Code != http.StatusOK || decodeBody[struct{ Count int }](t, waiting).Count != 1 {
		t.Fatalf("Bob's waiting count: status=%d body=%s, want 1", waiting.Code, waiting.Body.String())
	}
	if closedWithOpen, _, err := IssueAsksOwed(t.Context(), rig.database); err != nil || closedWithOpen != 1 {
		t.Fatalf("issues owed a withdrawal = %d, %v, want only the control issue", closedWithOpen, err)
	}
	if result, err := rig.served.repairIssueAsksOf(t.Context(), issue, nil); err != nil || result.Withdrawn != 0 {
		t.Fatalf("repair withdrew the daemon's ask: result=%+v err=%v", result, err)
	}
}

func assertVisibleAskCounts(t *testing.T, rig *brokerTokenRig, priority, issue, controlIssue string, controlCount int) {
	t.Helper()
	for _, path := range []string{
		"/api/v1/issues?project=" + brokerTestProject,
		"/api/v1/issues?advances=" + priority,
	} {
		response := rig.asPerson(t, http.MethodGet, path, nil)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", path, response.Code, response.Body.String())
		}
		got := make(map[string]int)
		for _, row := range decodeBody[[]model.IssueSummary](t, response) {
			got[row.Key] = row.OpenAsks
		}
		if control, found := got[controlIssue]; got[issue] != 1 || !found || control != controlCount {
			t.Fatalf("%s open asks = %v, want %s=1 and %s=%d", path, got, issue, controlIssue, controlCount)
		}
	}
	total := 1 + controlCount
	var seenPriority bool
	for _, row := range listTestPriorities(t, rig.handler) {
		if row.ID == priority && row.Work.OpenAsks != total {
			t.Fatalf("priority %s open asks = %d, want %d", priority, row.Work.OpenAsks, total)
		}
		seenPriority = seenPriority || row.ID == priority
	}
	if !seenPriority {
		t.Fatalf("priority %s is absent", priority)
	}

	response := rig.asPerson(t, http.MethodGet, "/api/v1/projects", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("list projects: status=%d body=%s", response.Code, response.Body.String())
	}
	for _, project := range decodeBody[[]model.Project](t, response) {
		if project.Key == brokerTestProject {
			if project.OpenAsks != total {
				t.Fatalf("project %s open asks = %d, want %d", project.Key, project.OpenAsks, total)
			}
			return
		}
	}
	t.Fatalf("project %s is absent", brokerTestProject)
}

func TestTheDaemonsAskStillWaitsOnThePersonAfterAReply(t *testing.T) {
	t.Parallel()
	rig, caller, issue := daemonAskRig(t, testServerOptions{})
	path := "/api/v2/issues/" + issue
	assigned := rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+issue, map[string]string{"assignee": "alice"})
	if assigned.Code != http.StatusOK {
		t.Fatalf("assign the issue: status=%d body=%s", assigned.Code, assigned.Body.String())
	}
	id := requireDaemonAskCreated(t, postDaemonAsk(t, rig, caller, issue, "")).ID
	reply := func(askID, turn string) string {
		t.Helper()
		response := rig.asPerson(t, http.MethodPost, path+"/comments", map[string]any{"ask_id": askID, "body": "What failed?"})
		if response.Code != http.StatusCreated {
			t.Fatalf("reply to %s: status=%d body=%s, want 201", askID, response.Code, response.Body.String())
		}
		posted := decodeBody[commentWriteResponse](t, response)
		if posted.AskWaitingOn != turn || posted.ID == "" {
			t.Fatalf("reply to %s: status=%d body=%s, want turn %s", askID, response.Code, response.Body.String(), turn)
		}
		return posted.ID
	}
	waiting := func() {
		t.Helper()
		response := rig.asPerson(t, http.MethodGet, "/api/v1/me/asks/waiting-count", nil)
		if response.Code != http.StatusOK || decodeBody[struct{ Count int }](t, response).Count != 1 {
			t.Fatalf("Alice's waiting count: status=%d body=%s, want 1", response.Code, response.Body.String())
		}
	}
	earlierReply := reply(id, "human")
	ordinary := seededID(t, rig, "ask", "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "An ordinary question"})
	reply(ordinary, "agent")
	waiting()
	// A reply recorded by an older writer may still hand the turn to the agent.
	if tag, err := rig.database.Pool.Exec(t.Context(), `update comments set turn = 'agent' where id = $1`, earlierReply); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("record the older reply's turn: %v, rows=%d", err, tag.RowsAffected())
	}
	closeIssue(t, rig.handler, issue)
	waiting()
	reply(id, "human")
	waiting()
}

func TestAPersonMayAnswerTheDaemonsAskOnAClosedIssue(t *testing.T) {
	t.Parallel()
	listener, _ := closedIssueListener(t)
	rig, caller, issue := daemonAskRig(t, testServerOptions{envoyURL: listener.URL, clock: clocktest.Held()})
	closeIssue(t, rig.handler, issue)
	open := func(t *testing.T) string {
		t.Helper()
		return requireDaemonAskCreated(t, postDaemonAsk(t, rig, caller, issue, "")).ID
	}
	t.Run("answer", func(t *testing.T) {
		id := open(t)
		// Model a change of current asker without changing the opening event.
		tag, err := rig.database.Pool.Exec(t.Context(), `update asks set author = '{"kind":"session","id":"next-asker"}' where id = $1`, id)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("change current asker: %v, rows=%d", err, tag.RowsAffected())
		}
		answer := rig.asPerson(t, http.MethodPut, "/api/v2/asks/"+id+"/state", map[string]any{
			"state": "answered", "expected_edited_at": nil, "selected": []string{"Fix it"},
		})
		if answer.Code != http.StatusOK {
			t.Fatalf("answer: status=%d body=%s, want 200", answer.Code, answer.Body.String())
		}
		ask := decodeBody[askWriteV2](t, answer)
		if ask.State != "answered" || ask.Answer == nil || ask.Answer.User != "alice" || len(ask.Answer.Selected) != 1 || ask.Answer.Selected[0] != "Fix it" {
			t.Fatalf("answered ask = %+v, want Alice's answer 'Fix it'", ask)
		}
	})
	t.Run("resolve", func(t *testing.T) {
		id := open(t)
		if retract := rig.asPerson(t, http.MethodPut, "/api/v2/asks/"+id+"/state", map[string]any{
			"state": "retracted", "reason": "Withdraw the question.",
		}); retract.Code != http.StatusConflict || responseCode(t, retract) != "ISSUE_CLOSED" {
			t.Fatalf("retract: status=%d body=%s, want 409 ISSUE_CLOSED", retract.Code, retract.Body.String())
		}
		resolved := rig.asPerson(t, http.MethodPut, "/api/v2/asks/"+id+"/state", map[string]any{
			"state": "resolved", "reason": "Already tracked elsewhere.",
		})
		if resolved.Code != http.StatusOK {
			t.Fatalf("resolve: status=%d body=%s, want 200", resolved.Code, resolved.Body.String())
		}
		ask := decodeBody[askWriteV2](t, resolved)
		if ask.State != "resolved" || ask.Resolution == nil || ask.Resolution.Kind != "resolved" || ask.Resolution.Actor.ID != "alice" {
			t.Fatalf("resolved ask = %+v, want Alice's resolution", ask)
		}
	})
	t.Run("reply", func(t *testing.T) {
		id := open(t)
		path := "/api/v2/issues/" + issue + "/comments"
		for _, spelling := range []string{strings.ToUpper(id), strings.ReplaceAll(id, "-", ""), "urn:uuid:" + id} {
			assertRefusedOnClosedIssue(t, "the following daemon's direct reply using "+spelling, rig.serve(caller.presenting(t,
				http.MethodPost, path, closedIssueDaemonToken, map[string]any{"ask_id": spelling, "body": "An agent's reply."})))
		}
		reply := rig.asPerson(t, http.MethodPost, path, map[string]any{
			"ask_id": "urn:uuid:" + id, "body": "Which check failed?", "mentions": []map[string]string{{"target": "session:s1"}},
		})
		assertCreatedOnClosedIssue(t, "a person's ask reply", reply)
		comment := decodeBody[model.Comment](t, reply)
		if comment.ID == "" || deref(comment.AskID) != id || comment.Author.ID != "alice" {
			t.Fatalf("reply = %+v, want Alice's comment on %s", comment, id)
		}
		assertRefusedOnClosedIssue(t, "a session's nested reply to the daemon's ask", sessionRequest(t, rig.handler, http.MethodPost, path, map[string]any{
			"reply_to": comment.ID, "body": "An agent's reply.", "actor": sessionActor(),
		}))
		attempts := settledCommentDeliveries(t, rig.database, comment.ID)
		if len(attempts) != 1 || attempts[0].State != "sent" {
			t.Fatalf("reply's mentions = %+v, want one sent delivery to s1", attempts)
		}
		assertRefusedOnClosedIssue(t, "a session's delivery reply to the daemon's ask", bearerRequest(t, rig.handler,
			http.MethodPost, "/api/v2/comments/"+comment.ID+"/replies", map[string]any{
				"attempt": 1, "target": "session:s1", "body": "An agent's callback.", "actor": map[string]string{"kind": "session", "id": "s1"},
			}))
	})
	t.Run("person credential acting through a session", func(t *testing.T) {
		id := open(t)
		const token = "acting-for-alice"
		rig.broker.Says(token, personScopedTokenAnswer(caller.jkt))
		for _, request := range []*http.Request{
			caller.presenting(t, http.MethodPut, "/api/v2/asks/"+id+"/state", token, map[string]any{
				"state": "answered", "expected_edited_at": nil, "selected": []string{"Fix it"},
			}),
			caller.presenting(t, http.MethodPut, "/api/v2/asks/"+id+"/state", token, map[string]any{
				"state": "resolved", "reason": "An agent resolved it.",
			}),
			caller.presenting(t, http.MethodPost, "/api/v2/issues/"+issue+"/comments", token, map[string]any{
				"ask_id": id, "body": "An agent's reply.",
			}),
		} {
			assertRefusedOnClosedIssue(t, request.Method+" "+request.URL.Path, rig.serve(request))
		}
	})
}

func TestAnotherSessionStillCannotAskOnAClosedIssue(t *testing.T) {
	t.Parallel()
	rig, caller, issue := daemonAskRig(t, testServerOptions{})
	closeIssue(t, rig.handler, issue)
	path := "/api/v2/issues/" + issue + "/asks"
	const crossProject, noScope, personToken = "other-project-daemon", "daemon-session-no-scope", "daemon-session-for-a-person"
	rig.broker.Says(crossProject, liveDaemonTokenOf(caller.jkt, "OTHER"))
	daemonSession := "legion-daemon:" + brokerTestProject
	unscoped := liveNamedToken(caller.jkt)
	unscoped.Session = daemonSession
	rig.broker.Says(noScope, unscoped)
	person := personScopedTokenAnswer(caller.jkt)
	person.Session = daemonSession
	rig.broker.Says(personToken, person)
	for _, tt := range []struct{ name, token string }{
		{"other project's daemon", crossProject},
		{"daemon session without legion-status", noScope},
		{"daemon session acting for a person", personToken},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assertRefusedOnClosedIssue(t, tt.name, rig.serve(caller.presenting(t, http.MethodPost, path, tt.token, map[string]any{
				"question": "May this session ask?",
			})))
		})
	}
	t.Run("delegated broker token", func(t *testing.T) {
		const token = "delegated-closed-issue-ask"
		rig.broker.SaysRaw(token, delegationWireAnswer(t, caller.jkt, "s1"))
		delegated := createInteractionIssue(t, rig.handler, "ACME", "A delegate's issue", "# Spec")
		closeIssue(t, rig.handler, delegated.Key)
		requireDelegationRefusal(t, "an ask under delegation", rig.serve(caller.presenting(t, http.MethodPost,
			"/api/v2/issues/"+delegated.Key+"/asks", token, map[string]any{"question": "May the delegate ask?"})))
	})
	t.Run("spoofed actor", func(t *testing.T) {
		assertRefusedOnClosedIssue(t, "the shared token naming the daemon", sessionRequest(t, rig.handler, http.MethodPost, path, map[string]any{
			"question": "May this session ask?",
			"actor":    map[string]any{"kind": "session", "id": daemonSession, "proven": true, "project": brokerTestProject},
		}))
	})
	t.Run("v1 route", func(t *testing.T) {
		assertRefusedOnClosedIssue(t, "the proper daemon on v1", rig.serve(caller.presenting(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", closedIssueDaemonToken, map[string]any{
			"question": "May this session ask on v1?",
		})))
	})
}

func TestAnotherAskOnAClosedIssueStillCannotBeAnswered(t *testing.T) {
	t.Parallel()
	rig, caller, issue := daemonAskRig(t, testServerOptions{})
	path := "/api/v2/issues/" + issue + "/asks"
	// This credential proves the right name and project but not legion-status.
	unscoped := liveNamedToken(caller.jkt)
	unscoped.Session = "legion-daemon:" + brokerTestProject
	const token = "unscoped-daemon-session"
	rig.broker.Says(token, unscoped)
	created := rig.serve(caller.presenting(t, http.MethodPost, path, token, map[string]any{"question": "An ordinary question"}))
	if created.Code != http.StatusCreated {
		t.Fatalf("open an ordinary ask: status=%d body=%s, want 201", created.Code, created.Body.String())
	}
	id := decodeBody[askWriteV2](t, created).ID
	closeIssue(t, rig.handler, issue)
	assertRefusedOnClosedIssue(t, "an answer to the ordinary ask", rig.asPerson(t, http.MethodPut, "/api/v2/asks/"+id+"/state", map[string]any{
		"state": "answered", "expected_edited_at": nil, "text": "Already done.",
	}))
	assertRefusedOnClosedIssue(t, "a resolution of the ordinary ask", rig.asPerson(t, http.MethodPut, "/api/v2/asks/"+id+"/state", map[string]any{
		"state": "resolved", "reason": "Already tracked.",
	}))
	assertCreatedOnClosedIssue(t, "an ordinary reply", rig.asPerson(t, http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{
		"ask_id": id, "body": "An ordinary comment still works.",
	}))
}

func TestTheIssueDaemonsAskSurvivesRequestKeyExpiry(t *testing.T) {
	t.Parallel()
	rig, caller, issue := daemonAskRig(t, testServerOptions{})
	var openID string
	for _, when := range []string{"open", "closed"} {
		t.Run(when, func(t *testing.T) {
			if when == "closed" {
				closeIssue(t, rig.handler, issue)
				previous := rig.asPerson(t, http.MethodGet, "/api/v2/asks/"+openID, nil)
				if previous.Code != http.StatusOK || decodeBody[askWriteV2](t, previous).State != "open" {
					t.Fatalf("the daemon's earlier ask after close: status=%d body=%s, want it still open", previous.Code, previous.Body.String())
				}
			}
			key := "failure-episode-" + when
			first := requireDaemonAskCreated(t, postDaemonAsk(t, rig, caller, issue, key))
			if when == "open" {
				openID = first.ID
			}
			if tag, err := rig.database.Pool.Exec(t.Context(), `update request_keys set created_at = now() - interval '2 days' where idempotency_key = $1`, key); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("age request key: %v, rows=%d", err, tag.RowsAffected())
			}
			if err := sweepRequestKeys(t.Context(), rig.database.Pool); err != nil {
				t.Fatalf("sweep request keys: %v", err)
			}
			var cached bool
			if err := rig.database.Pool.QueryRow(t.Context(), `select exists (select 1 from request_keys where idempotency_key = $1)`, key).Scan(&cached); err != nil || cached {
				t.Fatalf("request key after sweep: cached=%t, err=%v", cached, err)
			}
			replay := requireDaemonAskCreated(t, postDaemonAsk(t, rig, caller, issue, key))
			if replay.ID != first.ID || replay.OpenedEventID != first.OpenedEventID {
				t.Fatalf("replay after expiry = %s/%d, want original %s/%d", replay.ID, replay.OpenedEventID, first.ID, first.OpenedEventID)
			}
			var count int
			if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key = $1 and type = 'ask.opened'`, issue).Scan(&count); err != nil {
				t.Fatalf("count stored openings: %v", err)
			}
			if want := map[string]int{"open": 1, "closed": 2}[when]; count != want {
				t.Fatalf("ask.opened events after replay on %s issue = %d, want %d", when, count, want)
			}
		})
	}
}
