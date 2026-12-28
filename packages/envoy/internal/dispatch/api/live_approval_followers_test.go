package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The session's own project is visible to the reader, so only the follower's recorded actor hides it.
func TestTheLiveFeedNamesNoFollowerThatActedForAHiddenProject(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{lifetime: t.Context()})
	issue := rig.issue(t, brokerTestProject, "Approval replies on the live feed", map[string]any{"spec": "# Spec\n\nReadable specification."})
	rig.makePrivate(t)
	const outsider = "feed-reader@example.com"
	seedMember(t, rig.database, rig.deps, outsider, "full", "")
	owner := decodeBody[model.Issue](t, rig.asPerson(t, http.MethodGet, "/api/v1/issues/"+issue, nil))
	const token = "live-feed-requester"
	answer := liveNamedToken(rig.caller.jkt)
	answer.Session, answer.Projects = "live-feed-requesting-session", []string{privateTestProject}
	seedExec(t, rig.database, "a visible session acting under a private credential", `insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ($1, $2, true, $3)`, answer.Session, brokerTestProject, brokerTestPerson)
	rig.broker.Says(token, answer)
	requested := rig.send(t, token, http.MethodPost, "/api/v1/artifacts/"+owner.PrimaryArtifactID+"/approval-requests", map[string]any{})
	requireTaken(t, "request the approval for a hidden project", requested, http.StatusCreated)
	ask := decodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, requested).Ask

	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	dial := func(t *testing.T, login string) *socketClient {
		t.Helper()
		return openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=private-read-test", asUser(login)).
			servedBy(rig.database).read()
	}
	readers := []string{brokerTestPerson, outsider}
	live := map[string]*socketClient{}
	after := eventHead(t, rig.database)
	for _, login := range readers {
		live[login] = dial(t, login)
		subscribeEvents(t, live[login], "events", nil)
	}
	replied := rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"ask_id": ask.ID, "body": "A reply on the approval."})
	requireTaken(t, "reply on the approval", replied, http.StatusCreated)
	comment := decodeBody[model.Comment](t, replied)

	requireRecipients := func(t *testing.T, client *socketClient, login string) {
		t.Helper()
		for {
			frame, event := nextEvent(t, client, "events")
			var payload struct {
				ID       string   `json:"id"`
				Sessions []string `json:"ask_sessions"`
			}
			if event.Type != "comment.created" {
				continue
			}
			if err := json.Unmarshal(event.Payload, &payload); err != nil {
				t.Fatal(err)
			}
			if payload.ID != comment.ID {
				continue
			}
			if named := slices.Contains(payload.Sessions, answer.Session); named != (login == brokerTestPerson) {
				t.Errorf("the reply names the session that asked for a hidden project to %s: %t: %s", login, named, frame.Event)
			}
			return
		}
	}
	for _, login := range readers {
		t.Run("live to "+login, func(t *testing.T) { requireRecipients(t, live[login], login) })
		t.Run("replayed to "+login, func(t *testing.T) {
			client := dial(t, login)
			if start := subscribeEventsStart(t, client, "events", &after); !start.ReplayComplete {
				t.Fatalf("the resume skipped the backlog: %+v", start)
			}
			requireRecipients(t, client, login)
		})
	}
}
