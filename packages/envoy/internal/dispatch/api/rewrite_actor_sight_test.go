package api

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A real Rewrite records the person's act, not a session-shaped stand-in for that person. Both
// feeds must remove the act's credential details only for a reader who cannot see that session.
func TestARewritesUserActorKeepsOnlyItsHiddenSessionActInTheRealFeeds(t *testing.T) {
	t.Parallel()
	rig := newSourceQuestionRig(t)
	createInteractionIssue(t, rig.handler, rlsHush, "The hidden session's project", "Its private text.")
	placeSessions(t, rig.database, rlsHush, sightHidden)
	ask := rig.ask(rewriteQuestion)
	token := personalTokenOwnedBy(t, rig.database, "alice", model.ScopePerson)
	requested := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/asks/"+ask+"/rewrites?session="+sightHidden, nil, token)
	if requested.Code != http.StatusAccepted {
		t.Fatalf("the person's Rewrite through a session act: %d %s", requested.Code, requested.Body.String())
	}
	question := rig.sideQuestionOf(ask)
	answered := rig.writer(t, http.MethodPost, "/api/v1/messages/"+question+"/reply", map[string]any{"attempt": 1, "body": agentAnswer}, "")
	if answered.Code != http.StatusCreated {
		t.Fatalf("the writer's answer: %d %s", answered.Code, answered.Body.String())
	}
	rig.waitRewrite(ask, model.RewriteRewritten)
	stored := rig.rewriteEdit(ask)
	if stored.Rewrite == nil || stored.Rewrite.AskedBy.Kind != "user" || stored.Rewrite.AskedBy.ID != "alice" ||
		stored.Rewrite.AskedBy.Act == nil || stored.Rewrite.AskedBy.Act.Session != sightHidden ||
		stored.Rewrite.AskedBy.Act.TokenID == "" || len(stored.Rewrite.AskedBy.Act.Scopes) == 0 {
		t.Fatalf("the stored Rewrite has no complete user act to mask: %+v", stored.Rewrite)
	}
	feed := func(login, version string) ([]sightEvent, string) {
		t.Helper()
		response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/"+version+"/issues/"+rig.issue+"/events", nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("%s's %s feed: %d %s", login, version, response.Code, response.Body.String())
		}
		if version == "v1" {
			return decodeBody[[]sightEvent](t, response), response.Body.String()
		}
		return decodeBody[page[sightEvent]](t, response).Items, response.Body.String()
	}
	for _, version := range []string{"v1", "v2"} {
		_, alice := feed("alice", version)
		if _, bob := feed("bob", version); bob != alice {
			t.Fatalf("all-public %s feed bytes differ between the two readers", version)
		}
	}
	makeRLSPrivate(t, rig.database, rig.broker.deps.Events, rlsHush)
	for _, version := range []string{"v1", "v2"} {
		for _, login := range []string{"alice", "bob"} {
			events, _ := feed(login, version)
			found := false
			for _, event := range events {
				var payload struct {
					ID      string                `json:"id"`
					Rewrite *model.AskRewriteEdit `json:"rewrite"`
				}
				if event.Type != "ask.edited" || json.Unmarshal(event.Payload, &payload) != nil || payload.ID != ask {
					continue
				}
				found = true
				if payload.Rewrite == nil {
					t.Fatal("the real feed dropped the Rewrite record")
				}
				want := stored.Rewrite.AskedBy
				if login == "bob" {
					want.Act = &model.ActorAct{Session: sightHidden}
				}
				if !reflect.DeepEqual(payload.Rewrite.AskedBy, want) {
					t.Fatalf("%s's %s rewrite.asked_by = %+v, want %+v", login, version, payload.Rewrite.AskedBy, want)
				}
			}
			if !found {
				t.Fatalf("%s's %s feed holds no ask.edited of the rewritten ask", login, version)
			}
		}
	}
}
