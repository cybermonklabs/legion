package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestTheLiveFeedCountsOnlyTheReferencesItsReaderSees(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{lifetime: t.Context()})
	const outsider = "feed-reader@example.com"
	seedMember(t, rig.database, rig.deps, outsider, "full", "")
	issue := rig.issue(t, brokerTestProject, "Questions cited from two projects", nil)
	hidden := rig.issue(t, privateTestProject, "The hidden citation", nil)
	visible := rig.issue(t, brokerTestProject, "The visible citation", nil)
	citedAsk := func(question string) string {
		t.Helper()
		opened := rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": question})
		requireTaken(t, "open the ask", opened, http.StatusCreated)
		ask := decodeBody[model.Ask](t, opened).ID
		for _, from := range []string{hidden, visible} {
			cited := rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+from+"/comments", map[string]any{"body": "It waits for dispatch://" + issue + "/ask/" + ask + "."})
			requireTaken(t, "cite the ask from "+from, cited, http.StatusCreated)
		}
		return ask
	}
	first, second := citedAsk("Which way does the issue go?"), citedAsk("Who goes first?")
	answer := func(ask string) {
		t.Helper()
		requireTaken(t, "answer the ask", rig.asPerson(t, http.MethodPost, "/api/v1/asks/"+ask+"/answer", map[string]any{"text": "To the left.", "expected_edited_at": nil}), http.StatusOK)
	}
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	dial := func(t *testing.T, login string) *socketClient {
		t.Helper()
		return openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=private-read-test", asUser(login)).
			servedBy(rig.database).read()
	}
	requireCount := func(t *testing.T, client *socketClient, ask string, want int) {
		t.Helper()
		for {
			frame, event := nextEvent(t, client, "events")
			if event.Type != "ask.answered" {
				continue
			}
			var payload struct {
				ID    string `json:"id"`
				Count *int   `json:"referenced_by_count"`
			}
			if err := json.Unmarshal(event.Payload, &payload); err != nil {
				t.Fatal(err)
			}
			if payload.ID != ask {
				continue
			}
			if payload.Count == nil || *payload.Count != want {
				t.Errorf("the feed counts %s references of the ask, want %d: %s", jsonOf(payload.Count), want, frame.Event)
			}
			return
		}
	}

	after := eventHead(t, rig.database)
	public := dial(t, outsider)
	subscribeEvents(t, public, "events", nil)
	answer(first)
	requireCount(t, public, first, 2)

	rig.makePrivate(t)
	readers := map[string]int{brokerTestPerson: 2, outsider: 1}
	live := map[string]*socketClient{}
	for login := range readers {
		live[login] = dial(t, login)
		subscribeEvents(t, live[login], "events", nil)
	}
	answer(second)
	for login, want := range readers {
		t.Run("live to "+login, func(t *testing.T) { requireCount(t, live[login], second, want) })
	}
	askCountFill(t, rig.database)
	for login, want := range readers {
		t.Run("replayed to "+login, func(t *testing.T) {
			client := dial(t, login)
			if start := subscribeEventsStart(t, client, "events", &after); !start.ReplayComplete {
				t.Fatalf("the resume skipped the backlog: %+v", start)
			}
			requireCount(t, client, first, want)
			requireCount(t, client, second, want)
		})
	}
}
