package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func closedIssueListener(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	return closedIssueListenerOn(t, time.Now)
}

func closedIssueListenerOn(t *testing.T, now func() time.Time) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	const sessions = `[{"session_id":"s1","title":"planner","capabilities":["aside","btw","steer"]}]`
	var sends atomic.Int32
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			writeSessionRecordAt(t, w, sessions, "s1", now())
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			sends.Add(1)
			_, _ = w.Write([]byte(`{"event_id":"closed-envelope","recipient":"s1"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	testcleanup.Add(t, listener.Close)
	return listener, &sends
}

func closeIssue(t *testing.T, handler http.Handler, key string) {
	t.Helper()
	closed := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]string{"status": "done"}, "alice")
	if closed.Code != http.StatusOK || !strings.Contains(closed.Body.String(), `"status":"done"`) {
		t.Fatalf("close issue: status=%d body=%s", closed.Code, closed.Body.String())
	}
}

func assertCreatedOnClosedIssue(t *testing.T, name string, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Code != http.StatusCreated {
		t.Fatalf("%s on a closed issue: status=%d body=%s", name, response.Code, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), `"issue_status":"done"`) {
		t.Fatalf("%s on a closed issue: advice does not report the done status: %s", name, response.Body.String())
	}
}

func assertRefusedOnClosedIssue(t *testing.T, name string, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"code":"ISSUE_CLOSED"`) {
		t.Fatalf("%s on a closed issue: status=%d body=%s, want 409 ISSUE_CLOSED", name, response.Code, response.Body.String())
	}
}

func TestClosedIssueTakesCommentsAndMessagesFromPeopleAndAgents(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Closed conversation", "before")
	closeIssue(t, handler, issue.Key)

	person := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "A person's comment after the close.",
	}, "alice")
	assertCreatedOnClosedIssue(t, "a person's comment", person)
	agent := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "An agent's comment after the close.", "actor": sessionActor(),
	})
	assertCreatedOnClosedIssue(t, "an agent's comment", agent)
	reply := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "An agent's reply in the person's thread.", "reply_to": decodeBody[model.Comment](t, person).ID,
		"actor": sessionActor(),
	})
	assertCreatedOnClosedIssue(t, "an agent's thread reply", reply)

	personMessage := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "A person's message after the close.",
	}, "alice")
	assertCreatedOnClosedIssue(t, "a person's message", personMessage)
	agentMessage := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "An agent's message after the close.", "actor": sessionActor(),
	})
	assertCreatedOnClosedIssue(t, "an agent's message", agentMessage)
	threadReply := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "A person's reply in the agent's thread.", "in_reply_to": decodeBody[model.Message](t, agentMessage).ID,
	}, "alice")
	assertCreatedOnClosedIssue(t, "a person's message reply", threadReply)

	events := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	body := events.Body.String()
	if events.Code != http.StatusOK || strings.Count(body, `"type":"comment.created"`) != 3 ||
		strings.Count(body, `"type":"message.created"`) != 2 || strings.Count(body, `"type":"message.answered"`) != 1 {
		t.Fatalf("closed issue's events: status=%d body=%s, want three comments, two messages and a reply", events.Code, body)
	}
}

func TestClosedIssueMessageReachesOnlyItsAuthorizedAssigneeOrDefault(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, assignee, defaultAssignee, want string
		revokeAssignee                        bool
	}{
		{name: "issue assignee", assignee: mentionBob, defaultAssignee: mentionCarol, want: mentionBob},
		{name: "unassigned issue", defaultAssignee: mentionCarol, want: mentionCarol},
		{name: "unreachable assignee", assignee: mentionGhost, defaultAssignee: mentionCarol, want: mentionCarol},
		{name: "access revoked before enrollment", assignee: mentionBob, defaultAssignee: mentionCarol, want: mentionCarol, revokeAssignee: true},
		{name: "neither recipient reachable", assignee: mentionGhost, defaultAssignee: mentionGhost},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newLegionStatusRig(t)
			rig.served.deps.ResolveWriteDestinations = func(ctx context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
				return outbox.SelectWriteDestinations(ctx, outbox.Deps{Store: rig.database}, ids)
			}
			seedPeople(t, rig.database, mentionBob, mentionCarol)
			key := rig.issue(t, nil, "", "done")
			seedExec(t, rig.database, "set the issue assignee and project default",
				`update issues set assignee = nullif($1, '') where key = $2`, tc.assignee, key)
			seedExec(t, rig.database, "set the project default",
				`update projects set default_assignee = $1 where key = $2`, tc.defaultAssignee, brokerTestProject)
			path := "/api/v2/issues/" + key + "/messages"
			sender := rig.credential(t, legionDaemonToken)
			plain := sender.send(t, http.MethodPost, path, map[string]any{"body": "Ordinary unaddressed message."})
			assertCreatedOnClosedIssue(t, "an ordinary message", plain)
			normal := decodeBody[model.Message](t, plain)
			if normal.Target != nil || len(normal.Deliveries) != 0 || strings.Contains(plain.Body.String(), `"notify_assignee"`) {
				t.Fatalf("the ordinary message unexpectedly targets a recipient: %+v", normal)
			}
			if !strings.Contains(plain.Body.String(), `"write_recipients"`) {
				t.Fatalf("the ordinary message must report its write recipients: %s", plain.Body.String())
			}
			read := mentionFixture{handler: rig.handler, database: rig.database, issue: key}
			for _, person := range []string{mentionBob, mentionCarol} {
				read.threadRowCount(t, person, normal.ID, 0)
			}
			const text = "Who can repair the failed check on this closed issue?"
			if tc.revokeAssignee {
				seedExec(t, rig.database, "make issue access depend on a project grant",
					`update projects set visibility = 'private' where key = $1`, brokerTestProject)
				for _, person := range []string{mentionBob, mentionCarol} {
					seedExec(t, rig.database, "grant the proposed recipient project access", `
						insert into project_access (project_key, principal_kind, principal, added_by)
						values ($1, 'person', $2, '{"kind":"user","id":"alice"}')`, brokerTestProject, person)
				}
				seedExec(t, rig.database, "revoke the primary recipient's grant after the message insert", `
					create function test_revoke_assignee() returns trigger language plpgsql as $$
					begin
						delete from project_access a
						using issues i
						where i.key = new.issue_key and a.project_key = i.project_key
						  and a.principal_kind = 'person' and a.principal = i.assignee;
						return new;
					end $$;
					create trigger test_revoke_assignee after insert on messages
					for each row execute function test_revoke_assignee()`)
			}
			caller, requestKey := newBrokerCaller(t), uuid.NewString()
			const token = "closed-issue-recipient-test"
			rig.broker.Says(token, liveDaemonToken(caller.jkt))
			send := func() *httptest.ResponseRecorder {
				req := caller.presenting(t, http.MethodPost, path, token, map[string]any{
					"body": text, "notify_assignee": true, "actor": daemonSessionOf(brokerTestProject),
				})
				req.Header.Set(contracts.IdempotencyKeyHeader, requestKey)
				return rig.serve(req)
			}
			sent := send()
			if tc.want == "" {
				if sent.Code != http.StatusBadRequest || !strings.Contains(sent.Body.String(), "neither the issue assignee nor the project default is reachable") {
					t.Fatalf("the unaddressable message answered %d, want a refusal explaining the missing recipient: %s", sent.Code, sent.Body.String())
				}
				var messages int
				if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from messages where issue_key = $1 and body = $2`, key, text).
					Scan(&messages); err != nil || messages != 0 {
					t.Fatalf("the refused message left %d writes, want none: %v", messages, err)
				}
				return
			}
			assertCreatedOnClosedIssue(t, "a message for the accountable person", sent)
			message := decodeBody[model.Message](t, sent)
			for _, person := range []string{mentionBob, mentionCarol} {
				if person != tc.want {
					read.threadRowCount(t, person, message.ID, 0)
					continue
				}
				read.threadRowCount(t, person, message.ID, 1)
				rows := read.v2Threads(t, person, "unread")
				if len(rows) != 1 || rows[0].ThreadID != message.ID || !rows[0].Unread || rows[0].Reply.FirstLine != text {
					t.Fatalf("the accountable person %s's Inbox returned %+v, want the exact unread message %s", person, rows, message.ID)
				}
			}
			if tc.want == mentionBob {
				seedExec(t, rig.database, "reassign the issue after delivery",
					`update issues set assignee = $1 where key = $2`, mentionCarol, key)
			}
			replay := send()
			assertCreatedOnClosedIssue(t, "the same keyed message", replay)
			type receipt struct {
				ID             string `json:"id"`
				NotifyAssignee bool   `json:"notify_assignee"`
			}
			for _, response := range []struct {
				name string
				*httptest.ResponseRecorder
			}{{"initial response", sent}, {"keyed replay", replay}} {
				answer := decodeBody[receipt](t, response.ResponseRecorder)
				if answer.ID != message.ID || !answer.NotifyAssignee {
					t.Errorf("%s must confirm delivery of %s: %s", response.name, message.ID, response.Body.String())
				}
				if strings.Contains(response.Body.String(), tc.want) {
					t.Errorf("%s exposes the Inbox recipient: %s", response.name, response.Body.String())
				}
			}
			events := rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+key+"/events", nil)
			if events.Code != http.StatusOK {
				t.Fatalf("read the closed issue's events: status=%d body=%s", events.Code, events.Body.String())
			}
			type loggedMessage struct {
				Type    string `json:"type"`
				Payload struct {
					ID           string   `json:"id"`
					ThreadLogins []string `json:"thread_logins"`
				} `json:"payload"`
			}
			found := false
			for _, event := range decodeBody[[]loggedMessage](t, events) {
				if event.Type != "message.created" || event.Payload.ID != message.ID {
					continue
				}
				found = true
				for _, login := range event.Payload.ThreadLogins {
					if login == tc.want {
						t.Errorf("issue events expose the Inbox recipient: %v", event.Payload.ThreadLogins)
					}
				}
			}
			if !found {
				t.Fatalf("issue events must contain the delivered message %s: %s", message.ID, events.Body.String())
			}
			read.threadRowCount(t, tc.want, message.ID, 1)
			if tc.want == mentionBob {
				read.threadRowCount(t, mentionCarol, message.ID, 0)
			}
		})
	}
}

func TestOnlyTheProjectDaemonCanUseTheKeyForAnAssigneeMessage(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			rig := newLegionStatusRig(t)
			seedPeople(t, rig.database, mentionBob)
			issue := rig.issue(t, nil, "", "done")
			seedExec(t, rig.database, "assign the closed issue", `update issues set assignee = $1 where key = $2`, mentionBob, issue)
			path := "/api/" + version + "/issues/" + issue + "/messages"
			caller := newBrokerCaller(t)
			const token = "test-daemon-notifying-assignee"
			rig.broker.Says(token, liveDaemonToken(caller.jkt))
			input := map[string]any{"body": "Who can repair the failed check?", "notify_assignee": true, "actor": daemonSessionOf(brokerTestProject)}
			signed := func(key string) *httptest.ResponseRecorder {
				req := caller.presenting(t, http.MethodPost, path, token, input)
				req.Header.Set(contracts.IdempotencyKeyHeader, key)
				return rig.serve(req)
			}
			browser := func(key string, payload any) *httptest.ResponseRecorder {
				req := withPerson(brokerRequest(t, http.MethodPost, path, payload, "", ""), brokerTestPerson)
				req.Header.Set(contracts.IdempotencyKeyHeader, key)
				return rig.serve(req)
			}
			assertBrowserRefused := func(answer *httptest.ResponseRecorder) {
				t.Helper()
				if answer.Code != http.StatusBadRequest || answer.Header().Get(contracts.IdempotencyReplayedHeader) != "" ||
					!strings.Contains(answer.Body.String(), "only the issue project's daemon") {
					t.Errorf("browser obtained the daemon's receipt or key status: %d %s", answer.Code, answer.Body.String())
				}
			}
			assertDaemonSent := func(key string) {
				t.Helper()
				answer := signed(key)
				if answer.Code != http.StatusCreated || !strings.Contains(answer.Body.String(), `"notify_assignee":true`) {
					t.Errorf("browser prevented the daemon's keyed send: %d %s", answer.Code, answer.Body.String())
				}
			}
			before := uuid.NewString()
			assertBrowserRefused(browser(before, input))
			assertDaemonSent(before)
			after := uuid.NewString()
			assertDaemonSent(after)
			assertBrowserRefused(browser(after, input))
			same := uuid.NewString()
			assertCreatedOnClosedIssue(t, "a browser's ordinary message", browser(same, map[string]string{"body": "Ordinary message."}))
			assertDaemonSent(same)
		})
	}
}

func TestPrivateAssigneeEnrollmentIsNotNamedInLaterReplies(t *testing.T) {
	t.Parallel()
	rig := newLegionStatusRig(t)
	rig.served.deps.ResolveWriteDestinations = func(ctx context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, outbox.Deps{Store: rig.database}, ids)
	}
	seedPeople(t, rig.database, mentionBob, mentionCarol)
	issue := rig.issue(t, nil, "", "done")
	seedExec(t, rig.database, "assign the issue", `update issues set assignee = $1 where key = $2`, mentionBob, issue)
	path := "/api/v1/issues/" + issue + "/messages"
	open := func() string {
		t.Helper()
		opened := rig.credential(t, legionDaemonToken).send(t, http.MethodPost, path,
			map[string]any{"body": "Who can repair the failed check?", "notify_assignee": true})
		assertCreatedOnClosedIssue(t, "the daemon's repair question", opened)
		return decodeBody[model.Message](t, opened).ID
	}
	reply := func(root, login, text, key string) *httptest.ResponseRecorder {
		t.Helper()
		input := map[string]any{"body": text, "in_reply_to": root}
		request := newDispatchRequest(t, http.MethodPost, path, input, login)
		if key != "" {
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
		}
		response := rig.serve(request)
		assertCreatedOnClosedIssue(t, "a person's reply", response)
		return response
	}
	assertAudience := func(response *httptest.ResponseRecorder, person string, visible bool) {
		t.Helper()
		answer := decodeBody[struct {
			ID         string                `json:"id"`
			Recipients model.WriteRecipients `json:"write_recipients"`
		}](t, response)
		named := slices.ContainsFunc(answer.Recipients.Items, func(recipient model.WriteRecipient) bool {
			return recipient.Kind == "person" && recipient.ID == person
		})
		if named != visible {
			t.Errorf("reply receipt for %s names %s: %t, want %t", answer.ID, person, named, visible)
		}
		events := rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+issue+"/events", nil)
		if events.Code != http.StatusOK {
			t.Fatalf("read issue events: %d %s", events.Code, events.Body.String())
		}
		type replyEvent struct {
			Type    string `json:"type"`
			Payload struct {
				ID           string   `json:"id"`
				ThreadLogins []string `json:"thread_logins"`
			} `json:"payload"`
		}
		rows := decodeBody[[]replyEvent](t, events)
		index := slices.IndexFunc(rows, func(event replyEvent) bool {
			return event.Type == "message.answered" && event.Payload.ID == answer.ID
		})
		if index < 0 {
			t.Fatalf("issue events do not contain the reply %s", answer.ID)
		}
		if named := slices.Contains(rows[index].Payload.ThreadLogins, person); named != visible {
			t.Errorf("public reply event for %s names %s: %t, want %t", answer.ID, person, named, visible)
		}
	}
	root := open()
	const question = "Please check the fix, " + carolLink + "."
	key := uuid.NewString()
	first := reply(root, brokerTestPerson, question, key)
	assertAudience(first, mentionBob, false)
	assertAudience(first, mentionCarol, true)
	inbox := mentionFixture{handler: rig.handler, database: rig.database, issue: issue}
	unread := inbox.v2Threads(t, mentionBob, "unread")
	firstMessage := decodeBody[model.Message](t, first)
	if len(unread) != 1 || unread[0].ThreadID != root || unread[0].Reply.ID != firstMessage.ID {
		t.Fatalf("the privately enrolled person's Inbox has %+v, want the new reply to %s", unread, root)
	}
	if marked := markThreadRead(t, rig.handler, mentionBob, root, firstMessage.CreatedAt); marked.Code != http.StatusNoContent {
		t.Fatalf("mark the private reply read: %d %s", marked.Code, marked.Body.String())
	}
	if unread := inbox.v2Threads(t, mentionBob, "unread"); len(unread) != 0 {
		t.Errorf("the recipient still has unread replies after marking the private thread read: %+v", unread)
	}
	events, payloads := readEventLogPage(t, rig.handler, "")
	mark := slices.IndexFunc(events, func(event eventLogRow) bool { return event.Type == "user_thread_state.updated" })
	if mark < 0 {
		t.Fatal("the project event log has no thread read mark")
	}
	var written struct {
		Payload model.UserThreadStateEventPayload `json:"payload"`
	}
	if err := json.Unmarshal(payloads[events[mark].ID], &written); err != nil {
		t.Fatal(err)
	}
	if written.Payload.Login != mentionBob || written.Payload.ThreadID != "" {
		t.Errorf("private thread read mark = %+v, want a refresh for the recipient without the thread ID", written.Payload)
	}
	reply(root, mentionBob, "I will repair the check.", "")
	assertAudience(reply(root, brokerTestPerson, "Thanks for taking it.", ""), mentionBob, true)
	replayed := reply(root, brokerTestPerson, question, key)
	if replayed.Header().Get(contracts.IdempotencyReplayedHeader) == "" ||
		decodeBody[model.Message](t, replayed).ID != firstMessage.ID {
		t.Fatalf("the earlier reply did not replay: %s", replayed.Body.String())
	}
	assertAudience(replayed, mentionBob, false)

	root = open()
	assertAudience(reply(root, brokerTestPerson, "Please check the fix, "+bobLink+".", ""), mentionBob, true)
}

func TestClosedIssueDeliversACommentMentionItsRetryAndTheAgentsReply(t *testing.T) {
	t.Parallel()
	clock := clocktest.Held()
	listener, sends := closedIssueListenerOn(t, clock.Now)
	handler, database := newTargetedMessageHandlerOn(t, listener.URL, clock)
	issue := createInteractionIssue(t, handler, "TEST", "Closed mention", "before")
	closeIssue(t, handler, issue.Key)

	created := postMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Look at this after the close.", "mentions": []map[string]any{{"target": "session:s1"}},
	})
	assertCreatedOnClosedIssue(t, "a mentioning comment", created)
	comment := decodeMentionedComment(t, created)
	if len(comment.Deliveries) != 1 || comment.Deliveries[0].State != "pending" || comment.Deliveries[0].Attempt != 1 ||
		comment.Deliveries[0].SessionID != nil {
		t.Fatalf("closed issue's mention delivery = %#v, want attempt 1 pending, naming no session yet", comment.Deliveries)
	}
	if settled := settledCommentDeliveries(t, database, comment.ID); len(settled) != 1 || settled[0].State != "sent" {
		t.Fatalf("closed issue's mention attempts = %#v, want attempt 1 sent", settled)
	}
	if got := commentAttemptRow(t, database, comment.ID, "session:s1", 1); !strings.HasPrefix(got, "sent/") {
		t.Fatalf("closed issue's mention attempt row = %q, want it recorded as sent", got)
	}

	retry := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/deliveries",
		map[string]any{"delivery": "steer"}, "alice")
	if retry.Code != http.StatusCreated {
		t.Fatalf("retry a mention on a closed issue: status=%d body=%s", retry.Code, retry.Body.String())
	}
	if attempt := decodeBody[commentDeliveryRead](t, retry); attempt.Attempt != 2 {
		t.Fatalf("closed issue's mention retry = %#v, want its own attempt 2", attempt)
	}
	if state := awaitAttemptSettled(t, database, comment.ID, "session:s1", 2); state != "sent" {
		t.Fatalf("closed issue's mention retry settled %s, want attempt 2 sent", state)
	}
	if got := sends.Load(); got != 2 {
		t.Fatalf("listener sends = %d, want the first attempt and the retry", got)
	}

	answered := bearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 2, "target": "session:s1",
		"body": "Answered on the closed issue.",
	})
	if answered.Code != http.StatusCreated {
		t.Fatalf("agent's reply to a mention on a closed issue: status=%d body=%s", answered.Code, answered.Body.String())
	}
	if reply := decodeBody[model.Comment](t, answered); reply.ReplyTo == nil || *reply.ReplyTo != comment.ID {
		t.Fatalf("agent's reply = %#v, want it in the mentioning comment's thread", reply)
	}
	if got := commentAttemptRow(t, database, comment.ID, "session:s1", 2); !strings.HasPrefix(got, "sent/") {
		t.Fatalf("answered retry attempt row = %q, want it sent and answered", got)
	}
}

func TestClosedIssueDeliversAMessageItsRetryAndTheAgentsReply(t *testing.T) {
	t.Parallel()
	listener, sends := closedIssueListener(t)
	handler, _ := newTargetedMessageHandler(t, listener.URL)
	issue := createInteractionIssue(t, handler, "TEST", "Closed message", "before")
	closeIssue(t, handler, issue.Key)

	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "Did this ship?", "target": "session:s1", "delivery": "btw",
	}, "alice")
	assertCreatedOnClosedIssue(t, "a targeted message", created)
	message := decodeBody[model.Message](t, created)
	if len(message.Deliveries) != 1 || message.Deliveries[0].Attempt != 1 || message.Deliveries[0].State != "sent" ||
		message.Deliveries[0].SessionID != "s1" {
		t.Fatalf("closed issue's message delivery = %#v, want attempt 1 sent to s1", message.Deliveries)
	}

	retry := dispatchRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/deliveries",
		map[string]any{"delivery": "steer"}, "alice")
	if retry.Code != http.StatusCreated {
		t.Fatalf("retry a message on a closed issue: status=%d body=%s", retry.Code, retry.Body.String())
	}
	if attempt := decodeBody[model.MessageDelivery](t, retry); attempt.Attempt != 2 || attempt.State != "sent" {
		t.Fatalf("closed issue's message retry = %#v, want attempt 2 sent", attempt)
	}
	if got := sends.Load(); got != 2 {
		t.Fatalf("listener sends = %d, want the first attempt and the retry", got)
	}

	answered := bearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 2, "body": "It shipped.",
	})
	if answered.Code != http.StatusCreated {
		t.Fatalf("agent's reply to a message on a closed issue: status=%d body=%s", answered.Code, answered.Body.String())
	}
	if reply := decodeBody[model.Message](t, answered); reply.InReplyTo == nil || *reply.InReplyTo != message.ID {
		t.Fatalf("agent's reply = %#v, want it in the message's thread", reply)
	}
}

func TestClosedIssueTakesAnAnchoredCommentAndItsThread(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Closed anchors", "before the close")
	earlier := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Settled before the close.", "anchor": map[string]any{"artifact": "spec", "quote": "close"},
	}, "alice")
	if earlier.Code != http.StatusCreated {
		t.Fatalf("anchored comment before the close: status=%d body=%s", earlier.Code, earlier.Body.String())
	}
	resolvedRoot := decodeBody[model.Comment](t, earlier)
	if resolved := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+resolvedRoot.ID+"/resolve", map[string]any{}, "alice"); resolved.Code != http.StatusOK {
		t.Fatalf("resolve before the close: status=%d body=%s", resolved.Code, resolved.Body.String())
	}
	closeIssue(t, handler, issue.Key)

	anchored := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "About this line, after the close.", "anchor": map[string]any{"artifact": "spec", "quote": "before"},
	}, "alice")
	assertCreatedOnClosedIssue(t, "an anchored comment", anchored)
	root := decodeBody[model.Comment](t, anchored)
	if root.Anchor == nil || root.Anchor.ArtifactID != issue.PrimaryArtifactID || root.Anchor.Quote != "before" || root.Anchor.MarkID == "" {
		t.Fatalf("anchored comment's anchor = %#v, want a mark on the spec's quote", root.Anchor)
	}
	threadReply := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "An agent's reply in the anchored thread.", "reply_to": root.ID, "actor": sessionActor(),
	})
	assertCreatedOnClosedIssue(t, "a reply in an anchored thread", threadReply)
	if reply := decodeBody[model.Comment](t, threadReply); reply.ReplyTo == nil || *reply.ReplyTo != root.ID {
		t.Fatalf("anchored thread reply = %#v, want it under the anchored comment", reply)
	}

	reopening := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Not settled after all.", "reply_to": resolvedRoot.ID,
	}, "alice")
	assertCreatedOnClosedIssue(t, "a reply to a resolved anchored comment", reopening)
	read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/comments/"+resolvedRoot.ID, nil, "alice")
	if read.Code != http.StatusOK || decodeBody[model.Comment](t, read).Resolved {
		t.Fatalf("resolved root after a reply on the closed issue: status=%d body=%s, want it reopened", read.Code, read.Body.String())
	}
	events := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	if !strings.Contains(events.Body.String(), `"type":"comment.reopened"`) {
		t.Fatalf("closed issue's events = %s, want the reply's comment.reopened", events.Body.String())
	}
}

func TestClosedIssueStillRefusesEveryOtherWriteUntilReopened(t *testing.T) {
	t.Parallel()
	listener, _ := closedIssueListener(t)
	handler, _ := newTargetedMessageHandler(t, listener.URL)
	issue := createInteractionIssue(t, handler, "TEST", "Closed for other writes", "before")
	ask := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Open ask", "actor": sessionActor(),
	})
	if ask.Code != http.StatusCreated {
		t.Fatalf("ask before the close: status=%d body=%s", ask.Code, ask.Body.String())
	}
	askID := decodeBody[struct {
		ID string `json:"id"`
	}](t, ask).ID
	comment := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Open comment",
	}, "alice")
	if comment.Code != http.StatusCreated {
		t.Fatalf("comment before the close: status=%d body=%s", comment.Code, comment.Body.String())
	}
	commentID := decodeBody[model.Comment](t, comment).ID
	closeIssue(t, handler, issue.Key)

	assertRefusedOnClosedIssue(t, "a new ask", sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Later ask", "actor": sessionActor(),
	}))
	assertRefusedOnClosedIssue(t, "a suggestion", sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Replace before.", "anchor": map[string]any{"artifact": "spec", "quote": "before"},
		"suggestion": map[string]string{"replace_with": "after"}, "actor": sessionActor(),
	}))
	assertRefusedOnClosedIssue(t, "a document edit", sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "replace", "find": "before", "with": "after"}}, "actor": sessionActor(),
	}))
	assertRefusedOnClosedIssue(t, "an upload", multipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "later.md",
	}, "later.md", "text/markdown", []byte("later"), "alice"))
	assertRefusedOnClosedIssue(t, "a claim", bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/claim", map[string]any{
		"actor": claimActorBody("s1", "Implementer"),
	}))
	assertRefusedOnClosedIssue(t, "an ask answer", dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{}, "alice"))
	assertRefusedOnClosedIssue(t, "a comment resolve", dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+commentID+"/resolve", map[string]any{}, "alice"))

	text := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/text", nil, "alice")
	if text.Code != http.StatusOK || !strings.Contains(text.Body.String(), `"markdown":"before\n"`) {
		t.Fatalf("closed issue's spec after the refused writes: status=%d body=%s, want it unchanged", text.Code, text.Body.String())
	}

	reopened := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice")
	if reopened.Code != http.StatusOK || !strings.Contains(reopened.Body.String(), `"closed_at":null`) {
		t.Fatalf("reopen the closed issue: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	if created := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Reopened ask", "actor": sessionActor(),
	}); created.Code != http.StatusCreated {
		t.Fatalf("ask after reopen: status=%d body=%s", created.Code, created.Body.String())
	}
}
