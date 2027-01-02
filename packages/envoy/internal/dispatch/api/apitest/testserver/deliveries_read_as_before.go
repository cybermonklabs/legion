//go:build testhooks

package testserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func AgeAttemptPastTheRoleHolderWait(t *testing.T, database *store.Store, table, column, id string) {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(), `
		update `+table+` set created_at = created_at - make_interval(secs => $2)
		where `+column+` = $1 and attempt = 1
	`, id, (conversations.RoleHolderWaitForTest + time.Minute).Seconds())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("age attempt 1 of %s past the role holder wait: %v (%d rows)", id, err, tag.RowsAffected())
	}
}

func (rig *ReadAsBeforeRig) CommentReads(t *testing.T) apitest.ReadAsBeforeCommentReads {
	t.Helper()
	type listed struct {
		ID         string          `json:"id"`
		Deliveries json.RawMessage `json:"deliveries"`
	}
	reads := apitest.ReadAsBeforeCommentReads{V1: map[string]json.RawMessage{}, V2: map[string]json.RawMessage{}}
	for _, comment := range apitest.ReadDecoded[[]listed](t, rig.Handler, "/api/v1/issues/"+rig.Issue+"/comments") {
		reads.V1[comment.ID] = comment.Deliveries
	}
	for _, comment := range apitest.ReadDecoded[struct {
		Items []listed `json:"items"`
	}](t, rig.Handler, "/api/v2/issues/"+rig.Issue+"/comments?limit=200").Items {
		reads.V2[comment.ID] = comment.Deliveries
	}
	return reads
}

type ReadAsBeforeRig struct {
	Handler  http.Handler
	Database *store.Store
	Served   *api.ServerForTest
	Listener *apitest.ReadAsBeforeListener
	Clock    *clocktest.Fake
	Issue    string
	Comments []string
	Messages []string
}

func (rig *ReadAsBeforeRig) Mention(t *testing.T, body, target string) (string, *httptest.ResponseRecorder) {
	t.Helper()
	answered := apitest.PostMentionedCommentInBackground(t, rig.Handler, rig.Issue, map[string]any{
		"body": body, "mentions": []map[string]any{{"target": target}},
	})
	created := testwait.Receive(t, "the comment mentioning "+target+" to answer", answered)
	id := apitest.DecodeMentionedComment(t, created).ID
	rig.Comments = append(rig.Comments, id)
	return id, created
}

func (rig *ReadAsBeforeRig) UnansweredMention(t *testing.T, body, target string) (string, *httptest.ResponseRecorder) {
	t.Helper()
	release := rig.Listener.HoldLookups(t, apitest.ListenerLookupPath(target))
	defer release()
	return rig.Mention(t, body, target)
}

func (rig *ReadAsBeforeRig) DirectMessage(t *testing.T, body, session string, input map[string]any) string {
	t.Helper()
	sent := map[string]any{"body": body, "delivery": "steer"}
	for member, value := range input {
		sent[member] = value
	}
	return rig.CreatedMessage(t, body, apitest.PostAgentMessage(t, rig.Handler, session, sent, "alice"))
}

func (rig *ReadAsBeforeRig) IssueMessage(t *testing.T, body, target string) string {
	t.Helper()
	id := apitest.CreateIssueMessage(t, rig.Handler, rig.Issue, map[string]any{
		"body": body, "target": target, "delivery": "steer",
	}, "alice").ID
	rig.Messages = append(rig.Messages, id)
	return id
}

func (rig *ReadAsBeforeRig) IssueMessageInBackground(t *testing.T, body, target string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	return rig.InBackground(t, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/messages", map[string]any{
		"body": body, "target": target, "delivery": "steer",
	})
}

func (rig *ReadAsBeforeRig) InBackground(t *testing.T, method, target string, body any) <-chan *httptest.ResponseRecorder {
	t.Helper()
	request := apitest.NewDispatchRequest(t, method, target, body, "alice")
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		rig.Handler.ServeHTTP(response, request)
		answered <- response
	}()
	return answered
}

func (rig *ReadAsBeforeRig) CreatedMessage(t *testing.T, body string, created *httptest.ResponseRecorder) string {
	t.Helper()
	if created.Code != http.StatusCreated {
		t.Fatalf("send %q: status=%d body=%s", body, created.Code, created.Body.String())
	}
	id := apitest.DecodeBody[model.Message](t, created).ID
	rig.Messages = append(rig.Messages, id)
	return id
}

func (rig *ReadAsBeforeRig) RequireMessageCreated(t *testing.T, body, id string, created *httptest.ResponseRecorder) {
	t.Helper()
	if answered := rig.CreatedMessage(t, body, created); answered != id {
		t.Fatalf("send %q answered message %s, want %s", body, answered, id)
	}
}

func (rig *ReadAsBeforeRig) MessageWithFirstAttempt(t *testing.T, body string, claimed bool) string {
	t.Helper()
	return testwait.Until(t, "the message "+body+" to hold its first attempt", func() (string, bool) {
		var id string
		err := rig.Database.Pool.QueryRow(context.Background(), `
			select c.id::text from comments c join comment_deliveries d on d.comment_id = c.id and d.attempt = 1
			where c.body = $1 and (not $2::boolean or d.claimed_at is not null)
		`, body, claimed).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", false
		}
		if err != nil {
			t.Fatalf("read the first attempt of the message %s: %v", body, err)
		}
		return id, true
	})
}

func (rig *ReadAsBeforeRig) DeleteAs(t *testing.T, target string) {
	t.Helper()
	testwait.Until(t, "the delete of "+target+" to commit", func() (string, bool) {
		deleted := apitest.DispatchRequest(t, rig.Handler, http.MethodDelete, target, nil, "alice")
		switch deleted.Code {
		case http.StatusOK:
			return "", true
		case http.StatusConflict:
			return deleted.Body.String(), false
		}
		t.Fatalf("delete %s: status=%d body=%s", target, deleted.Code, deleted.Body.String())
		return "", false
	})
}
