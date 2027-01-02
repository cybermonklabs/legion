package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/answerstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire"
)

type answerHTTPRig struct {
	*brokerTokenRig
	host *httptest.Server
}

func newAnswerHTTPRig(t *testing.T) answerHTTPRig {
	t.Helper()
	host := httptest.NewUnstartedServer(nil)
	t.Cleanup(host.Close)
	rig := newBrokerTokenRig(t, func(options *ciphertoken.Options) {
		options.Origins = []string{"http://" + host.Listener.Addr().String()}
	})
	host.Config.Handler = rig.handler
	host.Start()
	return answerHTTPRig{rig, host}
}

func (rig answerHTTPRig) post(t *testing.T, path string, body any, caller *brokerCaller, secret string, bearer bool) (int, http.Header, []byte) {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, rig.host.URL+path, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if bearer {
		request.Header.Set("Authorization", "Bearer "+secret)
	} else {
		request.Header = caller.caller.Signed(t, http.MethodPost, rig.host.URL+path, secret).Header
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	request.Header.Set("Idempotency-Key", "repeated-client-key")
	response, err := rig.host.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	result, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, response.Header, result
}

func (rig answerHTTPRig) brokerage(t *testing.T, session, login, secret string) (*brokerCaller, answerstore.Binding) {
	t.Helper()
	c := newBrokerCaller(t)
	token := liveNamedToken(c.jkt)
	token.Session, token.Person, token.Projects = session, login, []string{"MCP"}
	rig.broker.Says(secret, token)
	principal := ciphertoken.Caller{Session: session, Person: login, ProjectScope: token.ProjectScope, Projects: token.Projects}.Principal()
	return c, answerstore.Binding{Session: session, Principal: principal}
}

func (rig answerHTTPRig) transaction(t *testing.T, f func(context.Context, pgx.Tx)) {
	t.Helper()
	tx, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	f(t.Context(), tx)
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestOneAnswerPerDelivery(t *testing.T) {
	rig := newAnswerHTTPRig(t)
	issue := createInteractionIssue(t, rig.handler, "MCP", "Answer origin", "Observed durable reply.")
	for _, kind := range []string{"comment", "message"} {
		t.Run(kind, func(t *testing.T) {
			a, b, thief := uuid.NewString(), uuid.NewString(), uuid.NewString()
			first, one := rig.brokerage(t, a, "alice", kind+"-first")
			second, two := rig.brokerage(t, b, "bob", kind+"-second")
			stranger, _ := rig.brokerage(t, thief, "alice", kind+"-stranger")
			destination := func() string {
				if kind == "message" {
					return createIssueMessage(t, rig.handler, issue.Key, map[string]any{"body": "Question for a runtime", "target": "session:" + a, "delivery": "steer"}, "alice").ID
				}
				return decodeMentionedComment(t, postMentionedComment(t, rig.handler, issue.Key, map[string]any{"body": "Question for a runtime", "delivery": "steer", "mentions": []map[string]any{{"target": "session:" + a}}})).ID
			}
			origin, other := destination(), destination()
			route := listenerwire.AnswerCommentReply
			if kind == "message" {
				route = listenerwire.AnswerMessageReply
			}
			grant := answerstore.Grant{Recipient: "session:" + a, Delivery: kind + ":delivery", Route: route, Origin: origin}
			key := listenerwire.AnswerKey(grant.Recipient, grant.Delivery, grant.Route, grant.Origin)
			path := func(id string) string { return "/api/v2/" + kind + "s/" + id + "/replies" }
			sealed := func(body string, attempt int, k string) map[string]any {
				value := map[string]any{"body": body, "attempt": attempt, "answer_key": k, "answer_recipient": grant.Recipient, "answer_delivery": grant.Delivery}
				if kind == "comment" {
					value["target"] = grant.Recipient
				}
				return value
			}
			check := func(client *brokerCaller, secret, id string, body any, want int, code string) (http.Header, []byte) {
				t.Helper()
				status, headers, data := rig.post(t, path(id), body, client, secret, false)
				if status != want || code != "" && !strings.Contains(string(data), code) {
					t.Fatalf("%s HTTP %d %s, want %d %s", kind, status, data, want, code)
				}
				return headers, data
			}
			check(first, kind+"-first", origin, sealed("not granted", 1, key), 403, "REPLY_FORBIDDEN")
			rig.transaction(t, func(ctx context.Context, tx pgx.Tx) {
				if err := answerstore.Issue(ctx, tx, grant, one); err != nil {
					t.Fatal(err)
				}
				if err := answerstore.RecordAttempt(ctx, tx, grant, grant.Recipient, 1); err != nil {
					t.Fatal(err)
				}
			})
			check(first, kind+"-first", origin, map[string]any{"attempt": 1, "body": "without a key"}, 403, "REPLY_FORBIDDEN")
			check(first, kind+"-first", origin, sealed("wrong key", 1, strings.Repeat("0", 32)), 422, "ANSWER_KEY_MISMATCH")
			const original = "one permanent answer"
			_, data := check(first, kind+"-first", origin, sealed(original, 1, key), 201, original)
			var saved struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(data, &saved); err != nil || saved.ID == "" {
				t.Fatalf("missing first post id: %s", data)
			}
			assertHidden := func(data []byte) {
				t.Helper()
				if bytes.Contains(data, []byte(original)) || bytes.Contains(data, []byte(saved.ID)) {
					t.Fatalf("refusal returned protected answer: %s", data)
				}
			}
			_, data = check(stranger, kind+"-stranger", origin, sealed("stolen", 1, key), 403, "REPLY_FORBIDDEN")
			assertHidden(data)
			personal := mintPersonalToken(t, rig.handler, "alice", "personal answer control", []string{model.ScopePerson})
			status, _, data := rig.post(t, path(origin), sealed("stolen by a person", 1, key), nil, personal.Token, true)
			if status != 403 {
				t.Fatalf("personal credential reply HTTP %d %s", status, data)
			}
			assertHidden(data)
			_, data = check(first, kind+"-first", other, sealed("redirected", 1, key), 409, "ANSWER_KEY_OTHER_TARGET")
			assertHidden(data)
			otherKey := listenerwire.AnswerKey(grant.Recipient, grant.Delivery, grant.Route, other)
			_, data = check(first, kind+"-first", other, sealed("redirected", 1, otherKey), 403, "REPLY_FORBIDDEN")
			assertHidden(data)
			if kind == "comment" {
				mcpSQL(t, rig.database.Pool, `insert into comment_deliveries(comment_id,target,attempt,delivery,session_id,state)
					values($1,$2,2,'steer',$3,'sent')`, origin, grant.Recipient, b)
			} else {
				mcpSQL(t, rig.database.Pool, `insert into message_deliveries(message_id,attempt,delivery,session_id,state)
					values($1,2,'steer',$2,'sent')`, origin, b)
			}
			rig.transaction(t, func(ctx context.Context, tx pgx.Tx) {
				if err := answerstore.Bind(ctx, tx, grant, two); err != nil {
					t.Fatal(err)
				}
				if err := answerstore.RecordAttempt(ctx, tx, grant, grant.Recipient, 2); err != nil {
					t.Fatal(err)
				}
				if _, err := tx.Exec(ctx, "update answer_post_keys set created_at=now()-interval '25 hours' where key=$1", key); err != nil {
					t.Fatal(err)
				}
			})
			headers, data := check(second, kind+"-second", origin, sealed("changed text", 2, key), 200, original)
			if headers.Get(answerReplayedHeader) != "?1" || !bytes.Contains(data, []byte(saved.ID)) {
				t.Fatalf("missing exact permanent replay: %s", data)
			}
			rig.transaction(t, func(ctx context.Context, tx pgx.Tx) {
				if err := answerstore.RevokeBinding(ctx, tx, grant, two); err != nil {
					t.Fatal(err)
				}
			})
			_, data = check(second, kind+"-second", origin, sealed("stale", 2, key), 403, "REPLY_FORBIDDEN")
			assertHidden(data)
			mcpSQL(t, rig.database.Pool, "update "+kind+"s set deleted_at=now() where id=$1", saved.ID)
			_, data = check(first, kind+"-first", origin, sealed("deleted", 1, key), 410, "ANSWER_POST_DELETED")
			assertHidden(data)
		})
	}
}

func testPriorReplyBinder(t *testing.T) {
	rig := newAnswerHTTPRig(t)
	issue := createInteractionIssue(t, rig.handler, "MCP", "Answer transfer", "One prior verified answer.")
	previous, next := uuid.NewString(), uuid.NewString()
	writer, old := rig.brokerage(t, previous, "alice", "original-runtime")
	replacement, successor := rig.brokerage(t, next, "bob", "replacement-runtime")
	target := "session:" + previous
	message := createIssueMessage(t, rig.handler, issue.Key, map[string]any{
		"body": "Is the work ready?", "target": target, "delivery": "steer",
	}, "alice")
	mcpSQL(t, rig.database.Pool, `update message_deliveries set session_id=$2,state='sent'
		where message_id=$1 and attempt=1`, message.ID, previous)
	grant := answerstore.Grant{Recipient: target, Route: listenerwire.AnswerMessageReply, Origin: message.ID}
	if err := rig.database.Pool.QueryRow(t.Context(), `select dedupe_id from delivery_intents
		where post_kind='message' and post_id=$1 and target=$2 and attempt=1`, message.ID, target).Scan(&grant.Delivery); err != nil {
		t.Fatal(err)
	}
	key := listenerwire.AnswerKey(grant.Recipient, grant.Delivery, grant.Route, grant.Origin)
	rig.transaction(t, func(ctx context.Context, tx pgx.Tx) {
		if err := rig.served.bindVerifiedPriorAnswer(ctx, tx, grant, key, old, successor, target, 1); !errors.Is(err, answerstore.ErrForbidden) {
			t.Fatalf("transfer accepted an unknown earlier outcome: %v", err)
		}
	})
	path := "/api/v1/messages/" + message.ID + "/reply"
	status, _, first := rig.post(t, path, map[string]any{"attempt": 1, "body": "prior answer from the original runtime"}, writer, "original-runtime", false)
	if status != http.StatusCreated {
		t.Fatalf("legacy post HTTP %d: %s", status, first)
	}
	var saved struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(first, &saved); err != nil || saved.ID == "" {
		t.Fatalf("legacy post has no id: %s", first)
	}
	rig.transaction(t, func(ctx context.Context, tx pgx.Tx) {
		if err := rig.served.bindVerifiedPriorAnswer(ctx, tx, grant, key, old, successor, target, 1); err != nil {
			t.Fatal(err)
		}
	})
	status, headers, replay := rig.post(t, path, map[string]any{
		"attempt": 1, "body": "must not replace the prior answer", "answer_key": key, "answer_recipient": target, "answer_delivery": grant.Delivery,
	}, replacement, "replacement-runtime", false)
	if status != http.StatusOK || headers.Get(answerReplayedHeader) != "?1" || !bytes.Contains(replay, []byte(saved.ID)) ||
		!bytes.Contains(replay, []byte("prior answer from the original runtime")) {
		t.Fatalf("successor did not replay the verified prior post: HTTP %d %s", status, replay)
	}
	var count int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from messages where in_reply_to=$1`, message.ID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("transfer stored %d answers: %v", count, err)
	}
}

func TestMessageTurnIsReadSearchReply(t *testing.T) {
	rig := newAnswerHTTPRig(t)
	issue := createInteractionIssue(t, rig.handler, "MCP", "Message turn", "Search and read without unrelated writes.")
	harness, reader := mcpHarnessDatabase(t)
	rig.served.deps.HarnessReader = reader
	session := mcpSessionFixture(t, harness, nil, false)
	caller, binding := rig.brokerage(t, session.String(), "alice", "c18-message-turn")
	message := createIssueMessage(t, rig.handler, issue.Key, map[string]any{"body": "Is the work ready?", "target": "session:" + session.String(), "delivery": "steer"}, "alice")
	grant := answerstore.Grant{Recipient: "session:" + session.String(), Delivery: "message:original", Route: listenerwire.AnswerMessageReply, Origin: message.ID}
	rig.transaction(t, func(ctx context.Context, tx pgx.Tx) {
		if err := answerstore.Issue(ctx, tx, grant, binding); err != nil {
			t.Fatal(err)
		}
		if err := answerstore.RecordAttempt(ctx, tx, grant, grant.Recipient, 1); err != nil {
			t.Fatal(err)
		}
	})
	origin := map[string]any{"recipient": grant.Recipient, "delivery": grant.Delivery, "route": grant.Route, "origin": grant.Origin}
	mcpSQL(t, harness, `insert into events(session_id,seq,kind,author,epoch,body)
		values($1,1,'turn_started','driver',3,$2)`, session, map[string]any{"kind": "message", "turn": 1, "answer_origin": origin})
	call := func(seq int, tool string, args map[string]any, want int, code string) []byte {
		t.Helper()
		id := uuid.NewString()
		mcpStartFixture(t, harness, session, seq, id, 3)
		status, _, result := rig.post(t, mcpPath, json.RawMessage(mcpCallFixture(t, tool, session, session, id, args)), caller, "c18-message-turn", false)
		if status != want || code != "" && !strings.Contains(string(result), code) {
			t.Fatalf("%s HTTP %d %s, want %d %s", tool, status, result, want, code)
		}
		return result
	}
	call(2, "dispatch_read", map[string]any{"issue": issue.Key}, 200, issue.Key)
	call(3, "dispatch_search", map[string]any{"query": "Message turn", "limit": 1}, 200, "")
	call(4, "dispatch_comment", map[string]any{"issue": issue.Key, "body": "forbidden message-turn write"}, 403, "REPLY_FORBIDDEN")
	origin["body"] = "an answer at the original message"
	origin["answer_key"] = listenerwire.AnswerKey(grant.Recipient, grant.Delivery, grant.Route, grant.Origin)
	call(5, mcpAnswerTool, origin, 200, "an answer at the original message")
	origin["origin"] = uuid.NewString()
	call(6, mcpAnswerTool, origin, 403, "REPLY_FORBIDDEN")
	mcpSQL(t, harness, `insert into events(session_id,seq,kind,author,epoch,body)
		values($1,7,'turn_started','driver',3,'{"kind":"assigned","turn":2}')`, session)
	call(8, "dispatch_comment", map[string]any{"issue": issue.Key, "body": "an assigned turn may write"}, 200, "an assigned turn may write")
}
