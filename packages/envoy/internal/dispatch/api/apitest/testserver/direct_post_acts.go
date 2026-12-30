//go:build testhooks

package testserver

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (rig *DirectPostRig) Take(t *testing.T, version, post string, attempt int, session string, extra map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{"state": "accepted", "actor": apitest.SessionActorOf(session)}
	maps.Copy(body, extra)
	return apitest.BearerRequest(t, rig.Handler, http.MethodPut, fmt.Sprintf("/api/%s/comments/%s/deliveries/%d/state", version, post, attempt), body)
}

func (rig *DirectPostRig) Retry(t *testing.T, post, mode, login string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/comments/"+post+"/deliveries",
		map[string]any{"target": "session:" + apitest.DirectSession, "delivery": mode}, login)
}

func (rig *DirectPostRig) RequireRetried(t *testing.T, what, post string, response *httptest.ResponseRecorder) model.CommentDelivery {
	t.Helper()
	if response.Code != http.StatusCreated {
		t.Fatalf("%s: status=%d body=%s, want 201", what, response.Code, response.Body.String())
	}
	AwaitIntentsSettled(t, rig.Database, post)
	return apitest.DecodeBody[model.CommentDelivery](t, response)
}

func (rig *DirectPostRig) DirectAnswer(t *testing.T, version, post, session string, input map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{"actor": apitest.SessionActorOf(session)}
	maps.Copy(body, input)
	return apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/"+version+"/comments/"+post+"/direct-replies", body)
}

func (rig *DirectPostRig) CarriedMessage(t *testing.T, author model.Actor, target, session, state, body string) string {
	t.Helper()
	ctx := context.Background()
	encoded, err := json.Marshal(author)
	if err != nil {
		t.Fatal(err)
	}
	var id string
	if err := rig.Database.Pool.QueryRow(ctx, `
		insert into messages (author, body, target) values ($1::jsonb, $2, $3) returning id::text`, encoded, body, target).Scan(&id); err != nil {
		t.Fatalf("write a base message to %s: %v", target, err)
	}
	if _, err := rig.Database.Pool.Exec(ctx, `
		insert into message_deliveries (message_id, attempt, delivery, session_id, state, envelope_id, requested_by)
		values ($1, 1, 'steer', $2, $3, 'envelope-carried', '{"kind":"user","id":"alice"}')`, id, session, state); err != nil {
		t.Fatalf("write the attempt of the base message %s: %v", id, err)
	}
	return id
}
