package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func pinsInMarkEvents(t *testing.T, events []json.RawMessage, login string) [][]string {
	t.Helper()
	var pins [][]string
	for _, raw := range events {
		var event struct {
			Type    string `json:"type"`
			Payload struct {
				Login string         `json:"login"`
				State userIssueState `json:"state"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			t.Fatal(err)
		}
		if event.Type == "user_state.updated" && event.Payload.Login == login {
			pins = append(pins, event.Payload.State.Dismissed)
		}
	}
	return pins
}

// TestAnotherPersonReadsOnlyThePinsWhoseItemTheyFind: a person's list of pins is free text, and its event reaches every full
// member. The one who pinned reads the list as written. Another reader gets the pins of items they can find, and a pin of an
// item that never was goes with those of the hidden ones, or two people together could tell the two apart.
func TestAnotherPersonReadsOnlyThePinsWhoseItemTheyFind(t *testing.T) {
	t.Parallel()
	const third, keeper, kept = "third@example.com", "keeper@example.com", "KEPT"
	rig := newBrokerTokenRigOn(t, testServerOptions{testHooks: true, lifetime: t.Context()})
	unknown := []string{"pinned_items:event:9007199254740991", "pinned_items:comment:" + missingResult, "pinned_items:page:1", "ask-1"}
	var visible, hidden, all []string
	var before int64
	var parent, last string
	pin := func(seq int) {
		t.Helper()
		requireTaken(t, "pin the items", dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v2/me/marks/issue/"+parent,
			map[string]any{"pinned_items": all, "seq": seq}, sightOutsider), http.StatusOK)
	}
	logOf := func(login, path string) []json.RawMessage {
		t.Helper()
		body := awaitHorizonRead(t, rig.database, path, func() string {
			response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
			requireTaken(t, path, response, http.StatusOK)
			return response.Body.String()
		}, func(body string) bool { return strings.Contains(body, last) }, func(body string) string { return body })
		var events []json.RawMessage
		if strings.HasPrefix(path, "/api/v2/") {
			var page logPage[json.RawMessage]
			if err := json.Unmarshal([]byte(body), &page); err != nil {
				t.Fatal(err)
			}
			return page.Items
		}
		if err := json.Unmarshal([]byte(body), &events); err != nil {
			t.Fatal(err)
		}
		return events
	}
	end := func() {
		t.Helper()
		last = createdIssue(t, "mark the end of the pins", rig.asPerson(t, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": sightSeen, "title": "End of pins", "force": true})).Key
	}
	requirePins := func(where string, events []json.RawMessage, want ...[]string) {
		t.Helper()
		if got := pinsInMarkEvents(t, events, sightOutsider); !slices.EqualFunc(got, want, slices.Equal[[]string]) {
			t.Errorf("%s shows the pins %q, want %q", where, got, want)
		}
	}

	fixture := sightFixtureOn(t, rig, func(f *sightFixture) {
		markers := func(of projectFixture) []string {
			created := postHandoff(t, rig.handler, of.issue, sightHandoffPhase, `{"plan":"done"}`)
			requireTaken(t, "hand off "+of.issue, created, http.StatusCreated)
			return []string{
				"pinned_items:event:" + f.lookup(`select min(id)::text from events where issue_key = $1`, of.issue),
				"pinned_items:ask:" + of.ask, "pinned_items:comment:" + of.comment, "pinned_items:message:" + of.message,
				"pinned_items:handoff:" + f.lookup(`select id::text from handoffs where issue_key = $1`, of.issue),
			}
		}
		parent, visible, hidden = f.seen.issue, markers(f.seen), markers(f.hidden)
		all = slices.Concat(visible, hidden, unknown)
		before = eventHead(t, rig.database)
		pin(1)
		end()
		for _, login := range []string{sightOutsider, sightControl, third} {
			for _, base := range []string{"/api/v1/events/log", "/api/v2/events"} {
				requirePins(login+"'s "+base+" while every project is public", logOf(login, fmt.Sprintf("%s?after=%d", base, before)), all)
			}
		}
	})
	if parent != fixture.seen.issue {
		t.Fatalf("the pins stand on %s, want %s", parent, fixture.seen.issue)
	}

	// Whoever sees every project reads each event as it was written, so one project stays hidden from the control too.
	requireTaken(t, "create "+kept, rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": kept, "name": "Kept"}), http.StatusCreated)
	by := model.Actor{Kind: "user", ID: brokerTestPerson}
	accessWrite(t, rig.database, "make "+kept+" private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, rig.deps.Events, kept, keeper, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, rig.deps.Events, kept, model.ProjectPrivate, by)
		return err
	})
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	dial := func(login string) *socketClient {
		t.Helper()
		return openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=pin-test", asUser(login)).
			servedBy(rig.database).read()
	}
	readers := []struct {
		login string
		event bool
		want  []string
	}{
		{sightOutsider, true, all},
		{sightControl, true, slices.Concat(visible, hidden)},
		{third, true, visible},
		{sightRestricted, false, nil},
	}
	live := make([]*socketClient, len(readers))
	for at, reader := range readers {
		live[at] = dial(reader.login)
		subscribeEvents(t, live[at], "events", nil)
	}
	afterFirst := eventHead(t, rig.database)
	pin(2)
	end()
	var cut time.Time
	if err := rig.database.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&cut); err != nil {
		t.Fatal(err)
	}
	for at, reader := range readers {
		var once, twice [][]string
		if reader.event {
			once, twice = [][]string{reader.want}, [][]string{reader.want, reader.want}
		}
		requirePins(reader.login+"'s live feed", readAgentMarkFrames(t, live[at], last), once...)
		replay := dial(reader.login)
		if start := subscribeEventsStart(t, replay, "events", &afterFirst); !start.ReplayComplete {
			t.Fatalf("%s's replay is incomplete: %+v", reader.login, start)
		}
		requirePins(reader.login+"'s replay", readAgentMarkFrames(t, replay, last), once...)
		for _, base := range []string{"/api/v1/events/log", "/api/v2/events"} {
			path := fmt.Sprintf("%s?after=%d", base, before)
			requirePins(reader.login+"'s "+base, logOf(reader.login, path), twice...)
			path += "&as_of=" + url.QueryEscape(cut.UTC().Format(time.RFC3339Nano))
			requirePins(reader.login+"'s "+base+" at a past time", logOf(reader.login, path), twice...)
		}
	}
	own := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/me/marks/issue/"+parent, nil, sightOutsider)
	requireTaken(t, "read the own mark", own, http.StatusOK)
	if mark := decodeBody[markV2](t, own); mark.PinnedItems == nil || !slices.Equal(*mark.PinnedItems, all) {
		t.Errorf("the one who pinned reads %s, want every pin as written", own.Body)
	}
}
