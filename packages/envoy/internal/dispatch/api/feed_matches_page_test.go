package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestTheFeedSaysOfAReadableIssueWhatItsPageSays(t *testing.T) {
	t.Parallel()
	const named, hidden = "asked-guest@example.com", "hidden-guest@example.com"
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{lifetime: t.Context()})
	f := accessFixture{handler: handler, database: database, deps: deps}
	for _, person := range []string{accessOwner, accessFull, named, hidden} {
		seedMember(t, database, deps, person, "full", "")
	}
	seedMember(t, database, deps, accessRestricted, "restricted", "")
	seen, secret := f.project(t, "SEEN"), f.project(t, "HIDDEN")
	for _, person := range []string{accessRestricted, accessFull, named, hidden} {
		namedPersonStatus(t, "list "+person, f.send(t, http.MethodPut, "/api/v2/projects/SEEN/access/persons/"+person, nil, accessOwner), http.StatusOK)
	}
	f.makePrivate(t, "SEEN")
	f.makePrivate(t, "HIDDEN")

	root := f.send(t, http.MethodPost, "/api/v1/issues/"+seen+"/comments", map[string]any{
		"body": "The notes are here.", "mentions": []map[string]string{{"target": "person:" + named}},
	}, accessOwner)
	namedPersonStatus(t, "name a person on the thread", root, http.StatusCreated)
	thread := decodeBody[model.Comment](t, root).ID
	seedExec(t, database, "subscribe a person whom no item names", `
		insert into user_threads (login, thread_id, kind, project_key, issue_key, read_through, replied_at, last_reply_id)
		values ($3, $1::uuid, 'comment', 'SEEN', $2, now() - interval '1 day', now(), $1::uuid)`, thread, seen, hidden)
	opened := f.send(t, http.MethodPost, "/api/v1/issues/"+seen+"/asks", map[string]any{"question": "Which way does the issue go?"}, accessOwner)
	namedPersonStatus(t, "open the ask", opened, http.StatusCreated)
	ask := decodeBody[struct {
		ID string `json:"id"`
	}](t, opened).ID
	namedPersonStatus(t, "cite the ask from the hidden project", f.send(t, http.MethodPost, "/api/v1/issues/"+secret+"/comments",
		map[string]any{"body": "It waits for dispatch://" + seen + "/ask/" + ask + "."}, accessOwner), http.StatusCreated)

	server := httptest.NewServer(handler)
	testcleanup.Add(t, server.Close)
	dial := func(t *testing.T, login string) *socketClient {
		t.Helper()
		return openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=feed-matches-page", asUser(login)).
			servedBy(database).read()
	}
	readers := []string{accessOwner, accessFull, accessRestricted}
	live := map[string]*socketClient{}
	after := eventHead(t, database)
	for _, login := range readers {
		live[login] = dial(t, login)
		subscribeEvents(t, live[login], "events", nil)
	}
	namedPersonStatus(t, "reply on the thread", f.send(t, http.MethodPost, "/api/v1/issues/"+seen+"/comments",
		map[string]any{"body": "Read the notes.", "reply_to": thread}, accessOwner), http.StatusCreated)
	namedPersonStatus(t, "answer the ask", f.send(t, http.MethodPost, "/api/v1/asks/"+ask+"/answer", map[string]any{"text": "To the left."}, accessOwner), http.StatusOK)
	namedPersonStatus(t, "retitle the issue", f.send(t, http.MethodPatch, "/api/v1/issues/"+seen, map[string]any{"title": "A new title"}, accessOwner), http.StatusOK)
	head := eventHead(t, database)

	members := func(t *testing.T, raw []byte) map[string]string {
		t.Helper()
		var event map[string]json.RawMessage
		if err := json.Unmarshal(raw, &event); err != nil {
			t.Fatalf("decode %s: %v", raw, err)
		}
		flat := map[string]string{}
		for name, value := range event {
			var payload map[string]any
			if name == "payload" && json.Unmarshal(value, &payload) == nil {
				for member, held := range payload {
					encoded, _ := json.Marshal(held)
					flat["payload."+member] = string(encoded)
				}
				continue
			}
			flat[name] = string(value)
		}
		return flat
	}
	pageOf := func(t *testing.T, login string) map[int64]map[string]string {
		t.Helper()
		read := f.send(t, http.MethodGet, "/api/v1/issues/"+seen+"/events?limit=50", nil, login)
		namedPersonStatus(t, "read the page as "+login, read, http.StatusOK)
		page := map[int64]map[string]string{}
		for _, raw := range decodeBody[[]json.RawMessage](t, read) {
			var event struct {
				ID int64 `json:"id"`
			}
			if err := json.Unmarshal(raw, &event); err != nil {
				t.Fatal(err)
			}
			if event.ID > after && event.ID <= head {
				page[event.ID] = members(t, raw)
			}
		}
		if len(page) < 3 {
			t.Fatalf("%s reads %d events of the three writes, want at least 3", login, len(page))
		}
		return page
	}
	compare := func(t *testing.T, client *socketClient, login string) {
		t.Helper()
		page := pageOf(t, login)
		for _, event := range page {
			t.Logf("PAGE %s %s logins=%s count=%s", login, event["type"], event["payload.thread_logins"], event["payload.referenced_by_count"])
		}
		for len(page) > 0 {
			frame, event := nextEvent(t, client, "events")
			want, asked := page[event.ID]
			if !asked {
				continue
			}
			delete(page, event.ID)
			got := members(t, frame.Event)
			names := slices.Sorted(maps.Keys(got))
			for name := range want {
				if _, held := got[name]; !held {
					names = append(names, name)
				}
			}
			for _, name := range names {
				if got[name] != want[name] {
					t.Errorf("DIFFERS %s %s", login, fmt.Sprintf("%s %s: feed %.160s, page %.160s", event.Type, name, got[name], want[name]))
				}
			}
		}
	}
	for _, login := range readers {
		t.Run("live to "+login, func(t *testing.T) { compare(t, live[login], login) })
		t.Run("replayed to "+login, func(t *testing.T) {
			client := dial(t, login)
			if start := subscribeEventsStart(t, client, "events", &after); !start.ReplayComplete {
				t.Fatalf("the resume skipped the backlog: %+v", start)
			}
			compare(t, client, login)
		})
	}
}
