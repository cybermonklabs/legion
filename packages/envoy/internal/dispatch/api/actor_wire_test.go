package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestWorkflowSocketKeepsPublicRecordsAndScopesTheirActors(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{lifetime: t.Context(), relay: true})
	public := rig.issue(t, brokerTestProject, "Original public work", nil)
	private := rig.issue(t, privateTestProject, "Private taking team", nil)
	rig.makePrivate(t)
	requireTaken(t, "reader only sees the original issue", rig.send(t, scopedToken, http.MethodGet, "/api/v2/issues/"+private, nil), http.StatusNotFound)
	requireTaken(t, "approved reader sees the taking team", rig.send(t, namingToken, http.MethodGet, "/api/v2/issues/"+private, nil), http.StatusOK)

	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	dial := func(t *testing.T, token string) *socketClient {
		t.Helper()
		header := rig.caller.presenting(t, http.MethodGet, "/ws/live", token, nil).Header
		return openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=actor-sight", header).
			servedBy(rig.database).read()
	}
	publicReader, approvedReader := dial(t, scopedToken), dial(t, namingToken)
	publicAfter := subscribeEvents(t, publicReader, "events", nil)
	approvedAfter := subscribeEvents(t, approvedReader, "events", nil)

	tx, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	foreignProject := privateTestProject
	actor := model.Actor{Kind: "session", ID: "foreign-workflow-actor", Project: &foreignProject, Proven: true}
	const result = "Original result stays visible"
	kinds := []string{report.TaskChangedEvent, report.Event, "handoff.recorded", model.PlanRecordedEventType}
	written := make(map[int64]string, len(kinds))
	for _, kind := range kinds {
		event, err := rig.deps.Events.Append(t.Context(), tx, model.Event{
			IssueKey: &public, Project: brokerTestProject, Type: kind, Actor: actor,
			Payload: map[string]any{"issue": public, "body": result},
		})
		if err != nil {
			t.Fatalf("append public %s: %v", kind, err)
		}
		written[event.ID] = kind
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	marker := rig.issue(t, brokerTestProject, "End of workflow actor control", nil)

	check := func(t *testing.T, client *socketClient, approved bool) {
		t.Helper()
		seen := make(map[int64]bool)
		for range 32 {
			frame, event := nextEvent(t, client, "events")
			if event.IssueKey != nil && *event.IssueKey == marker {
				if len(seen) != len(written) {
					t.Errorf("received only %d of %d public records", len(seen), len(written))
				}
				return
			}
			kind, wanted := written[event.ID]
			if !wanted {
				continue
			}
			seen[event.ID] = true
			var observed struct {
				Actor   model.Actor `json:"actor"`
				Payload struct {
					Issue string `json:"issue"`
					Body  string `json:"body"`
				} `json:"payload"`
			}
			if err := json.Unmarshal(frame.Event, &observed); err != nil {
				t.Fatal(err)
			}
			if observed.Payload.Issue != public || observed.Payload.Body != result {
				t.Errorf("%s changed the public result: %+v", kind, observed.Payload)
			}
			if approved {
				if observed.Actor.ID != actor.ID || observed.Actor.Project == nil || *observed.Actor.Project != foreignProject {
					t.Errorf("%s concealed the taking team from its own reader: %+v", kind, observed.Actor)
				}
			} else if observed.Actor.Kind != "system" || observed.Actor.ID == actor.ID || observed.Actor.Project != nil {
				t.Errorf("%s exposed a private actor on the public record: %+v", kind, observed.Actor)
			}
		}
		t.Fatal("the public marker did not reach the socket")
	}
	t.Run("live", func(t *testing.T) {
		check(t, publicReader, false)
		check(t, approvedReader, true)
	})
	t.Run("replay", func(t *testing.T) {
		for _, reader := range []struct {
			token    string
			after    int64
			approved bool
		}{{scopedToken, publicAfter, false}, {namingToken, approvedAfter, true}} {
			client := dial(t, reader.token)
			if start := subscribeEventsStart(t, client, "events", &reader.after); !start.ReplayComplete {
				t.Fatalf("resume could not include the original public writes: %+v", start)
			}
			check(t, client, reader.approved)
		}
	})
}
