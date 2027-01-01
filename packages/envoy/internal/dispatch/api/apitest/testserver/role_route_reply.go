//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type RoleRouteReplies struct {
	Listener *apitest.RoleRouteListener
	Handler  http.Handler
	Database *store.Store
	Issue    string
}

func NewRoleRouteReplies(t *testing.T) *RoleRouteReplies {
	t.Helper()
	return NewRoleRouteRepliesTraced(t, nil)
}

func NewRoleRouteRepliesTraced(t *testing.T, tracer pgx.QueryTracer) *RoleRouteReplies {
	t.Helper()
	listener := apitest.NewRoleRouteListener(t)
	handler, database, _ := NewTestServer(t, TestServerOptions{EnvoyURL: listener.Server.URL, Tracer: tracer, Relay: true})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Replies to a role route", "before")
	return &RoleRouteReplies{Listener: listener, Handler: handler, Database: database, Issue: issue.Key}
}

func (rig *RoleRouteReplies) Message(t *testing.T, role, holder, body string) model.Message {
	t.Helper()
	message := apitest.CreateIssueMessage(t, rig.Handler, rig.Issue, map[string]any{
		"body": body, "target": "role:" + role, "delivery": "steer",
	}, "alice")
	if settled := SettledMessageDelivery(t, rig.Database, message.ID, 1); settled.State != "sent" ||
		settled.SessionID != holder {
		t.Fatalf("the message to role:%s = %#v, want one attempt sent to %s", role, settled, holder)
	}
	return message
}

func (rig *RoleRouteReplies) Mention(t *testing.T, role, holder, body string) apitest.MentionedCommentRead {
	t.Helper()
	return rig.MentionOf(t, "role:"+role, holder, body)
}

func (rig *RoleRouteReplies) MentionOf(t *testing.T, target, holder, body string) apitest.MentionedCommentRead {
	t.Helper()
	comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, rig.Handler, rig.Issue, map[string]any{
		"body": body, "delivery": "steer", "mentions": []map[string]any{{"target": target}},
	}))
	attempts := SettledCommentDeliveries(t, rig.Database, comment.ID)
	if len(attempts) != 1 || attempts[0].SessionID == nil || *attempts[0].SessionID != holder || attempts[0].State != "sent" {
		t.Fatalf("the mention of %s = %#v, want one attempt sent to %s", target, attempts, holder)
	}
	return comment
}

func (rig *RoleRouteReplies) Direct(t *testing.T, session, body string) model.Message {
	t.Helper()
	response := apitest.PostAgentMessage(t, rig.Handler, session, map[string]any{"body": body, "delivery": "steer"}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("a direct message to %s: status=%d body=%s", session, response.Code, response.Body.String())
	}
	message := apitest.DecodeBody[model.Message](t, response)
	if got := SettledMessageDelivery(t, rig.Database, message.ID, 1); got.SessionID != session || got.State != "sent" {
		t.Fatalf("the direct message to %s = %#v, want one attempt sent to it", session, got)
	}
	return message
}

func NewRoleRouteRepliesPending(t *testing.T) *RoleRouteReplies {
	t.Helper()
	listener := apitest.NewRoleRouteListener(t)
	handler, database, _ := NewTestServer(t, TestServerOptions{EnvoyURL: listener.Server.URL})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Replies before the relay names a session", "before")
	return &RoleRouteReplies{Listener: listener, Handler: handler, Database: database, Issue: issue.Key}
}

func (rig *RoleRouteReplies) PendingMention(t *testing.T, target, body string) apitest.MentionedCommentRead {
	t.Helper()
	comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, rig.Handler, rig.Issue, map[string]any{
		"body": body, "delivery": "steer", "mentions": []map[string]any{{"target": target}},
	}))
	if session, state, _ := rig.CommentAttempt(t, comment); session != nil || state != "pending" {
		t.Fatalf("the mention of %s = session %v in state %s, want attempt 1 pending and naming no session",
			target, session, state)
	}
	return comment
}

func (rig *RoleRouteReplies) PendingDirect(t *testing.T, session, body string) model.Message {
	t.Helper()
	response := apitest.PostAgentMessage(t, rig.Handler, session, map[string]any{"body": body, "delivery": "steer"}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("a direct message to %s: status=%d body=%s", session, response.Code, response.Body.String())
	}
	message := apitest.DecodeBody[model.Message](t, response)
	if got := message.Deliveries; len(got) != 1 || got[0].SessionID != "" || got[0].State != "pending" {
		t.Fatalf("the direct message to %s = %#v, want attempt 1 pending and naming no session", session, got)
	}
	return message
}

func (rig *RoleRouteReplies) ReplyMessage(t *testing.T, message model.Message, session string, reply map[string]any, followUp bool) *httptest.ResponseRecorder {
	t.Helper()
	reply["actor"] = map[string]any{"kind": "session", "id": session}
	reply["attempt"] = 1
	path := "/api/v1/messages/" + message.ID + "/reply"
	if followUp {
		path += "?follow_up=true"
	}
	return apitest.BearerRequest(t, rig.Handler, http.MethodPost, path, reply)
}

func (rig *RoleRouteReplies) ReplyComment(t *testing.T, comment apitest.MentionedCommentRead, session string, reply map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	reply["actor"] = map[string]any{"kind": "session", "id": session}
	reply["attempt"] = 1
	return apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/reply", reply)
}

func (rig *RoleRouteReplies) MessageAttempt(t *testing.T, message model.Message) (session, state string, replyID *string) {
	t.Helper()
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select session_id, state, reply_id::text from message_deliveries where message_id = $1 and attempt = 1
	`, message.ID).Scan(&session, &state, &replyID); err != nil {
		t.Fatalf("read attempt 1 of message %s: %v", message.ID, err)
	}
	return session, state, replyID
}

func (rig *RoleRouteReplies) CommentAttempt(t *testing.T, comment apitest.MentionedCommentRead) (session *string, state string, replyID *string) {
	t.Helper()
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		select session_id, state, reply_id::text from comment_deliveries where comment_id = $1 and attempt = 1
	`, comment.ID).Scan(&session, &state, &replyID); err != nil {
		t.Fatalf("read attempt 1 of comment %s: %v", comment.ID, err)
	}
	return session, state, replyID
}
