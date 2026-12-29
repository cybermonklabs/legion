package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func keyedAnswerTargetRequest(t *testing.T, handler http.Handler, path string, body map[string]any, key string) *httptest.ResponseRecorder {
	t.Helper()
	request := rigRequest(t, http.MethodPost, path, body, "Authorization", "Bearer agent-token")
	request.Header.Set("Idempotency-Key", key)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func requireStoredAnswerTarget(t *testing.T, what string, message model.Message, id, target string) {
	t.Helper()
	if message.ID != id || target == "" && message.Target != nil || target != "" && (message.Target == nil || *message.Target != target) {
		t.Errorf("%s = id %s target %v, want id %s target %q", what, message.ID, message.Target, id, target)
	}
}

func requireAnswerTargetInThread(t *testing.T, handler http.Handler, path, id, target string) {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", path, response.Code, response.Body.String())
	}
	var thread messageRead
	if strings.HasPrefix(path, "/api/v2/") {
		read := decodeBody[messageReadV2](t, response)
		thread = messageRead{Message: read.shapedMessage, Replies: read.Replies}
	} else {
		thread = decodeBody[messageRead](t, response)
	}
	if thread.Message.ID == id {
		requireStoredAnswerTarget(t, path, thread.Message.Message, id, target)
		return
	}
	for _, reply := range thread.Replies {
		if reply.ID == id {
			requireStoredAnswerTarget(t, path, reply.Message, id, target)
			return
		}
	}
	t.Fatalf("GET %s holds no post %s: %s", path, id, response.Body.String())
}

func requireAnswerTargetInIssueList(t *testing.T, handler http.Handler, issue, id, target string) {
	t.Helper()
	path := "/api/v1/issues/" + issue + "/messages"
	response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", path, response.Code, response.Body.String())
	}
	for _, thread := range decodeBody[[]messageRead](t, response) {
		for _, reply := range thread.Replies {
			if reply.ID == id {
				requireStoredAnswerTarget(t, path, reply.Message, id, target)
				return
			}
		}
	}
	t.Fatalf("GET %s holds no reply %s: %s", path, id, response.Body.String())
}

func TestASessionsOrdinaryPostUnderItsOwnAnswerHasNoTarget(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			rig := newRoleRouteReplies(t)
			const role, holder = "ordinary-under-answer", "ses_ordinary_answer"
			rig.listener.claim(role, holder, true)
			root := rig.message(t, role, holder, "Which release?")
			first := rig.replyMessage(t, root, holder, map[string]any{"body": "Release one."}, false)
			if first.Code != http.StatusCreated {
				t.Fatalf("the first answer: status=%d body=%s", first.Code, first.Body.String())
			}
			answer := decodeBody[model.Message](t, first)
			input := map[string]any{"actor": sessionActorOf(holder), "body": "An ordinary note.", "in_reply_to": answer.ID}
			path := "/api/" + version + "/issues/" + rig.issue + "/messages"
			created := keyedAnswerTargetRequest(t, rig.handler, path, input, "ordinary-under-answer")
			if created.Code != http.StatusCreated {
				t.Fatalf("the ordinary post: status=%d body=%s", created.Code, created.Body.String())
			}
			ordinary := decodeBody[model.Message](t, created)
			requireStoredAnswerTarget(t, "create", ordinary, ordinary.ID, "")
			requireAnswerTargetInThread(t, rig.handler, "/api/"+version+"/messages/"+ordinary.ID, ordinary.ID, "")
			requireAnswerTargetInIssueList(t, rig.handler, rig.issue, ordinary.ID, "")
			repeated := keyedAnswerTargetRequest(t, rig.handler, path, input, "ordinary-under-answer")
			if repeated.Code != http.StatusCreated || !replayed(repeated) {
				t.Fatalf("the keyed repeat: status=%d replayed=%v body=%s", repeated.Code, replayed(repeated), repeated.Body.String())
			}
			requireStoredAnswerTarget(t, "keyed repeat", decodeBody[model.Message](t, repeated), ordinary.ID, "")
			for _, kind := range []string{"messages", "comments"} {
				retried := dispatchRequest(t, rig.handler, http.MethodPost, "/api/"+version+"/"+kind+"/"+ordinary.ID+"/deliveries",
					map[string]any{"delivery": "aside"}, "alice")
				if retried.Code != http.StatusNotFound {
					t.Errorf("%s Retry: status=%d body=%s, want 404", kind, retried.Code, retried.Body.String())
				}
			}
			followUp := rig.replyMessage(t, root, holder, map[string]any{"body": "An ordinary note."}, true)
			if followUp.Code != http.StatusOK {
				t.Fatalf("the existing same-body follow-up repeat: status=%d body=%s, want 200", followUp.Code, followUp.Body.String())
			}
			requireStoredAnswerTarget(t, "the existing same-body follow-up repeat", decodeBody[model.Message](t, followUp), ordinary.ID, "")
		})
	}
}

func TestAnAnswerTargetAloneAddsNoRecipientsOrDelivery(t *testing.T) {
	t.Parallel()
	rig := newRoleRouteReplies(t)
	const role, holder = "answer-target-no-send", "ses_answer_target"
	rig.listener.claim(role, holder, true)
	root := rig.message(t, role, holder, "Can this ship?")
	for _, kind := range []string{"messages", "comments"} {
		path := "/api/v1/" + kind + "/" + root.ID + "/reply"
		if kind == "comments" {
			root = rig.message(t, role, holder, "Can the second post ship?")
			path = "/api/v1/comments/" + root.ID + "/reply"
		}
		response := bearerRequest(t, rig.handler, http.MethodPost, path, sessionAnswerOf(holder, "Yes."))
		if response.Code != http.StatusCreated {
			t.Fatalf("%s: status=%d body=%s", path, response.Code, response.Body.String())
		}
		id := decodeBody[struct {
			ID string `json:"id"`
		}](t, response).ID
		var target *string
		var mentions, deliveries, intents, people, inboxRows int
		if err := rig.database.Pool.QueryRow(context.Background(), `
			select c.answer_target,
			       (select count(*) from comment_mentions m where m.comment_id = c.id),
			       (select count(*) from comment_deliveries d where d.comment_id = c.id),
			       (select count(*) from delivery_intents i where i.post_id = c.id),
			       (select count(*) from item_person_mentions p where p.comment_id = c.id),
			       (select count(*) from user_threads u where u.thread_id in (c.id, c.reply_to) and u.login <> 'alice')
			from comments c where c.id = $1`, id).Scan(&target, &mentions, &deliveries, &intents, &people, &inboxRows); err != nil {
			t.Fatalf("read the answer's recipients: %v", err)
		}
		if deref(target) != "role:"+role || mentions != 0 || deliveries != 0 || intents != 0 || people != 0 || inboxRows != 0 {
			t.Errorf("%s stored target %v, mentions %d, deliveries %d, intents %d, people %d, Inbox rows %d; want only role:%s",
				kind, target, mentions, deliveries, intents, people, inboxRows, role)
		}
		comment := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/comments/"+id, nil, "alice")
		if comment.Code != http.StatusOK {
			t.Fatalf("the answer's comment: status=%d body=%s", comment.Code, comment.Body.String())
		}
		if got := decodeBody[commentRead](t, comment).Comment; len(got.Mentions) != 0 || len(got.Deliveries) != 0 {
			t.Errorf("the answer's comment = %+v, want no mentions or deliveries", got)
		}
		retried := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/comments/"+id+"/deliveries", map[string]any{"delivery": "aside"}, "alice")
		if retried.Code != http.StatusNotFound {
			t.Errorf("comment Retry: status=%d body=%s, want 404", retried.Code, retried.Body.String())
		}
	}
}

func TestACarriedAnswerWithNoDeliveryKeepsItsTarget(t *testing.T) {
	t.Parallel()
	for _, copied := range []bool{true, false} {
		name := "an older build writes during the roll"
		if copied {
			name = "the copy carries an old answer"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			var database *store.Store
			if copied {
				database = openMovedPostsBase(t)
			} else {
				database = storetest.Open(t)
			}
			execAll(t, database, "write the older build's issue", []any{`insert into projects (key, name, default_assignee) values ('ANSWER', 'Carried answers', 'alice')`},
				[]any{`insert into issues (key, project_key, number, title, created_by, rank)
				values ('ANSWER-1', 'ANSWER', 1, 'Carried answers', '{"kind":"user","id":"alice"}', 'U0001')`})
			var root, answer string
			if err := database.Pool.QueryRow(ctx, `
				insert into messages (issue_key, author, body, target)
				values ('ANSWER-1', '{"kind":"user","id":"alice"}', 'A question.', 'role:carried-answer') returning id::text`).Scan(&root); err != nil {
				t.Fatalf("write the older build's question: %v", err)
			}
			if err := database.Pool.QueryRow(ctx, `
				insert into messages (issue_key, author, body, target, in_reply_to)
				values ('ANSWER-1', '{"kind":"session","id":"ses_carried_answer"}', 'An old answer.', 'role:carried-answer', $1) returning id::text`, root).Scan(&answer); err != nil {
				t.Fatalf("write the older build's answer: %v", err)
			}
			execAll(t, database, "write the answered attempt", []any{`
				insert into message_deliveries (message_id, attempt, delivery, session_id, state, reply_id, requested_by)
				values ($1, 1, 'steer', 'ses_carried_answer', 'sent', $2, '{"kind":"user","id":"alice"}')`, root, answer})
			if copied {
				if err := database.Migrate(ctx); err != nil {
					t.Fatalf("migrate the older build's answer: %v", err)
				}
				storetest.CopyMovedPosts(t, database)
			}
			listener := newRoleRouteListener(t)
			listener.claim("carried-answer", "ses_carried_answer", true)
			handler, _, _ := newTestServer(t, testServerOptions{store: database, envoyURL: listener.server.URL, relay: true})
			requireAnswerTargetInThread(t, handler, "/api/v1/messages/"+answer, answer, "role:carried-answer")
			repeatPath := "/api/v1/messages/" + root + "/reply"
			input := sessionAnswerOf("ses_carried_answer", "An old answer.")
			for run := range 2 {
				response := keyedAnswerTargetRequest(t, handler, repeatPath, input, "carried-answer")
				if response.Code != http.StatusOK {
					t.Fatalf("repeat of the carried answer: status=%d body=%s", response.Code, response.Body.String())
				}
				requireStoredAnswerTarget(t, "repeat of the carried answer", decodeBody[model.Message](t, response), answer, "role:carried-answer")
				if replayed(response) != (run == 1) {
					t.Errorf("repeat %d replayed=%v, want %v", run, replayed(response), run == 1)
				}
			}
			var mentions, deliveries, intents int
			if err := database.Pool.QueryRow(ctx, `
				select (select count(*) from comment_mentions where comment_id = $1),
				       (select count(*) from comment_deliveries where comment_id = $1),
				       (select count(*) from delivery_intents where post_id = $1)`, answer).Scan(&mentions, &deliveries, &intents); err != nil {
				t.Fatalf("read the carried answer's delivery rows: %v", err)
			}
			if mentions != 0 || deliveries != 0 || intents != 0 {
				t.Errorf("the carried answer has mentions %d deliveries %d intents %d before Retry, want none", mentions, deliveries, intents)
			}
			retried := dispatchRequest(t, handler, http.MethodPost, "/api/v1/messages/"+answer+"/deliveries", map[string]any{"delivery": "aside"}, "alice")
			if retried.Code != http.StatusCreated {
				t.Fatalf("Retry of the carried answer: status=%d body=%s", retried.Code, retried.Body.String())
			}
			if attempt := settledMessageDelivery(t, database, answer, 1); attempt.State != "sent" || attempt.SessionID != "ses_carried_answer" {
				t.Errorf("Retry of the carried answer = %+v, want sent to ses_carried_answer", attempt)
			}
		})
	}
}

func TestAnAnswersMessageTargetIsReadAtACut(t *testing.T) {
	t.Parallel()
	world, takeCut := newAsOfThreadWorld(t, "TARGETCUT")
	root := world.message(t, map[string]any{"body": "Which build?", "target": "session:asof-listener", "delivery": "steer"}, "alice")
	response := bearerRequest(t, world.handler, http.MethodPost, "/api/v1/messages/"+root.ID+"/reply", sessionAnswerOf("asof-listener", "Build one."))
	if response.Code != http.StatusCreated {
		t.Fatalf("the answer before the cut: status=%d body=%s", response.Code, response.Body.String())
	}
	answer := decodeBody[model.Message](t, response)
	cut := takeCut()
	read, _ := world.readAt(t, "/api/v1/messages/"+answer.ID, cut)
	found := false
	for _, reply := range member(read, "replies").([]any) {
		if member(reply, "id") == answer.ID {
			found = true
			if target := member(reply, "target"); target != "session:asof-listener" {
				t.Errorf("the answer's message target at the cut = %v, want session:asof-listener", target)
			}
		}
	}
	if !found {
		t.Errorf("the thread at the cut holds no answer %s: %v", answer.ID, read)
	}
	if strings.Contains(response.Body.String(), `"answer_target"`) {
		t.Errorf("the answer exposes the storage-only target: %s", response.Body.String())
	}
}
