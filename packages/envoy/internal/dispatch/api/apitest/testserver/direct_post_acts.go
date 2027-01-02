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

func (rig *DirectPostRig) Take(t *testing.T, post string, attempt int, session string, extra map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{"state": "accepted", "actor": apitest.SessionActorOf(session)}
	maps.Copy(body, extra)
	return apitest.BearerRequest(t, rig.Handler, http.MethodPut, fmt.Sprintf("/api/v2/comments/%s/deliveries/%d/state", post, attempt), body)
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
	encoded, err := json.Marshal(author)
	if err != nil {
		t.Fatal(err)
	}
	var id string
	if err := rig.Database.Pool.QueryRow(context.Background(), `
		insert into comments (direct_session_id, author, body, moved) values ($1, $2::jsonb, $3, true) returning id::text`, session, encoded, body).Scan(&id); err != nil {
		t.Fatalf("write an old message to %s: %v", target, err)
	}
	apitest.SeedExec(t, rig.Database, "the mention of the old message "+id, `
		insert into comment_mentions (comment_id, target, delivery, resolved_session_id) values ($1, $2, 'steer', $3)`, id, target, session)
	apitest.SeedExec(t, rig.Database, "the attempt of the old message "+id, `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, envelope_id, requested_by, queues_unknown_session)
		values ($1, $2, 1, 'steer', $3, $4, 'envelope-carried', '{"kind":"user","id":"alice"}', true)`, id, target, session, state)
	return id
}
