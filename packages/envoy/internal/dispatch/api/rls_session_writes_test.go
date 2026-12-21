package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestOutboxAndRoutesWithholdFromHiddenSessions(t *testing.T) {
	t.Parallel()
	const session = "ses_known_outside_project"
	for _, row := range []struct {
		name, method string
		path         func(projectFixture) string
		body         any
		accepted     int
	}{
		{"issue_route", http.MethodPatch, func(p projectFixture) string { return "/api/v1/issues/" + p.issue }, map[string]any{"route": "session:" + session}, http.StatusOK},
		{"ask_follower", http.MethodPut, func(p projectFixture) string { return "/api/v1/asks/" + p.ask + "/followers/" + session }, nil, http.StatusNoContent},
		{"comment_mention", http.MethodPost, func(p projectFixture) string { return "/api/v1/issues/" + p.issue + "/comments" }, map[string]any{"body": "Please look at this.", "mentions": []map[string]string{{"target": "session:" + session}}, "delivery": "btw"}, http.StatusCreated},
		{"document_mention", http.MethodPost, func(p projectFixture) string { return "/api/v1/artifacts/" + p.document + "/comments" }, map[string]any{"body": "Please look at this document.", "mentions": []map[string]string{{"target": "session:" + session}}, "delivery": "btw"}, http.StatusCreated},
		{"targeted_message", http.MethodPost, func(p projectFixture) string { return "/api/v1/issues/" + p.issue + "/messages" }, map[string]any{"body": "Please look at this.", "target": "session:" + session, "delivery": "btw"}, http.StatusCreated},
		{"inherited_message", http.MethodPost, func(p projectFixture) string { return "/api/v1/issues/" + p.issue + "/messages" }, nil, http.StatusCreated},
		{"claim", http.MethodPost, func(p projectFixture) string { return "/api/v1/issues/" + p.issue + "/claim" }, map[string]any{"actor": map[string]any{"kind": "session", "id": session}}, http.StatusOK},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newSightFixture(t)
			seedExec(t, f.rig.database, "give the session the visible project",
				`insert into agent_sessions (id, project_key) values ($1, $2)`, session, sightSeen)
			seedExec(t, f.rig.database, "tie it to a person outside HIDDEN",
				`insert into session_owners (session_id, login) values ($1, $2)`, session, sightOutsider)
			send := func(project projectFixture) *httptest.ResponseRecorder {
				body := row.body
				if row.name == "inherited_message" {
					seedExec(t, f.rig.database, "give the existing message its session target",
						`update messages set target = $2 where id = $1`, project.message, "session:"+session)
					body = map[string]any{"body": "The next part of the message.", "in_reply_to": project.message}
				}
				if row.name == "claim" {
					token := personalTokenOwnedBy(t, f.rig.database, sightControl, model.ScopePerson)
					seedExec(t, f.rig.database, "give the writer's token HIDDEN",
						`update agent_tokens set projects = array[$2::text] where id = $1`, personalTokenID(t, f.rig.database, token), sightHidden)
					return f.rig.serve(brokerRequest(t, row.method, row.path(project), body, "Bearer "+token, ""))
				}
				return dispatchRequest(t, f.rig.handler, row.method, row.path(project), body, sightControl)
			}
			rejected := send(f.hidden)
			if code := gateRefusalOf(rejected).Code; rejected.Code != http.StatusForbidden || code != "SESSION_OUTSIDE_PROJECT" {
				t.Errorf("%s to %s on HIDDEN: %d %s; want 403 SESSION_OUTSIDE_PROJECT", row.name, session, rejected.Code, rejected.Body.String())
			}
			allowed := send(f.seen)
			if allowed.Code != row.accepted {
				t.Errorf("same %s to %s on SEEN: %d %s; want %d", row.name, session, allowed.Code, allowed.Body.String(), row.accepted)
			}
		})
	}
}
