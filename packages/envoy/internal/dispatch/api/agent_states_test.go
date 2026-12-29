package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
)

const tmuxPlaceWire = `{` +
	`"socket":"/tmp/tmux-1000/default",` +
	`"server_pid":"4242",` +
	`"session_name":"legion",` +
	`"window_id":"@7",` +
	`"window_index":3,` +
	`"window_name":"infra-883",` +
	`"pane_id":"%12",` +
	`"pane_index":1,` +
	`"layout":"a1b2,180x44,0,0,7",` +
	`"zoomed":true` +
	`}`

// The full agents list must keep listener fields and heartbeat ordering independently of the
// states read's smaller, heartbeat-stable representation.
func TestTheAgentsListStillAnswersAsBefore(t *testing.T) {
	t.Parallel()
	listenerURL, _ := sessionsListener(t, `[
		{"session_id":"ses-stalled","title":"stalled","dir":"/w/s","machine_id":"box-s","host":"host-s","roles":["sre"],"capabilities":["steer"],"state":"unresponsive","last_seen":100},
		{"session_id":"ses-b","title":"b","dir":"/w/b","machine_id":"box-b","roles":[],"capabilities":[],"state":"live","last_seen":300},
		{"session_id":"ses-a","title":"a","dir":"/w/a","machine_id":"box-a","host":"host-a","roles":[],"capabilities":["aside"],"state":"live","last_seen":300,"tmux_place":`+tmuxPlaceWire+`},
		{"session_id":"ses-c","title":"c","dir":"/w/c","machine_id":"box-c","host":"host-c","roles":[],"capabilities":[],"state":"live","last_seen":200}
	]`)
	handler := agentsHandler(t, listenerURL)
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/agents", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/agents: status %d: %s", response.Code, response.Body.String())
	}
	rows := decodeBody[[]map[string]any](t, response)
	type listed struct {
		id       string
		lastSeen float64
		state    string
		host     string
	}
	want := []listed{
		{"ses-a", 300, envoy.StateLive, "host-a"},
		{"ses-b", 300, envoy.StateLive, "box-b"},
		{"ses-c", 200, envoy.StateLive, "host-c"},
		{"ses-stalled", 100, envoy.StateUnresponsive, "host-s"},
	}
	fields := []string{"capabilities", "dir", "host", "last_activity", "last_seen", "machine_id", "open_asks", "roles", "session_id", "state", "title"}
	if len(rows) != len(want) {
		t.Fatalf("GET /api/v1/agents lists %d rows, want %d: %s", len(rows), len(want), response.Body.String())
	}
	for index, row := range rows {
		got := listed{}
		got.id, _ = row["session_id"].(string)
		got.lastSeen, _ = row["last_seen"].(float64)
		got.state, _ = row["state"].(string)
		got.host, _ = row["host"].(string)
		if got != want[index] {
			t.Errorf("row %d is %+v, want %+v (newest heartbeat first, then by session id, last_seen the listener's number)", index, got, want[index])
		}
		wantFields := fields
		if got.id == "ses-a" {
			wantFields = slices.Sorted(slices.Values(append(slices.Clone(fields), "tmux_place")))
		}
		if keys := slices.Sorted(maps.Keys(row)); !slices.Equal(keys, wantFields) {
			t.Errorf("row %s carries %v, want %v", got.id, keys, wantFields)
		}
	}

	paged := dispatchRequest(t, handler, http.MethodGet, "/api/v2/agents?limit=200", nil, "alice")
	if paged.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/agents: status %d: %s", paged.Code, paged.Body.String())
	}
	if page := decodeBody[statesAnswer](t, paged); page.Total != len(rows) || !reflect.DeepEqual(page.Items, rows) {
		t.Errorf("GET /api/v2/agents answers %+v, want the %d rows GET /api/v1/agents answers", page, len(rows))
	}
}

func TestAgentsRosterHidesPrivateLiveAndSuspendedTitles(t *testing.T) {
	t.Parallel()
	const stamp = "2026-12-22T08:09:10.123456789Z"
	rig := newStatesRig(t,
		map[string]any{"session_id": "private-live", "title": "private running title", "projects": []string{"OPEN", "PRIV"}, "state": "live"},
		map[string]any{"session_id": "private-sleep", "title": "private suspended title", "host": "private host", "projects": []string{"OPEN", "PRIV"}, "state": "suspended", "marked_at": stamp, "owner": testMarkOwner},
		map[string]any{"session_id": "public-live", "title": "public title", "projects": []string{"OPEN"}, "state": "live"},
	)
	createTestProject(t, rig.handler, "PRIV", "OPEN")
	seedExec(t, rig.served.deps.Store, "only Alice can see the private project", `update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`)
	seedExec(t, rig.served.deps.Store, "the sessions' projects filled", `insert into session_projects_filled default values`)
	reads := 0
	active := readTestMark(t, "private-sleep", native.MarkStateStands)
	rig.served.deps.MarkOwners = marks.Owners{testMarkOwner: {}}
	rig.served.deps.ReadMark = func(ctx context.Context, owner, id string) (markstore.Reading, error) {
		reads++
		if id != "private-sleep" || owner != testMarkOwner {
			return markstore.Reading{}, fmt.Errorf("unexpected mark lookup of %s under %s", id, owner)
		}
		return active(ctx, owner, id)
	}
	path := "/api/v1/agents"
	outside := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "bob")
	if outside.Code != http.StatusOK || strings.Contains(outside.Body.String(), "private") || !strings.Contains(outside.Body.String(), "public title") || reads != 0 {
		t.Fatalf("outside viewer got %d %s, mark reads %d; want the public row alone and no mark lookup", outside.Code, outside.Body.String(), reads)
	}
	inside := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "alice")
	if inside.Code != http.StatusOK {
		t.Fatalf("project owner: %d %s", inside.Code, inside.Body.String())
	}
	rows := decodeBody[[]agentResponse](t, inside)
	if len(rows) != 3 || rows[1].SessionID != "private-sleep" || rows[1].SuspendedSince != stamp || rows[1].Title != "private suspended title" || reads != 1 {
		t.Fatalf("project owner's rows = %+v, mark reads %d", rows, reads)
	}
	active = readTestMark(t, "private-sleep", native.MarkStateEnded)
	ended := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "alice")
	if ended.Code != http.StatusOK || strings.Contains(ended.Body.String(), "private suspended title") || !strings.Contains(ended.Body.String(), "private running title") {
		t.Fatalf("after the mark ends: %d %s", ended.Code, ended.Body.String())
	}
	for _, query := range []string{
		"/api/v1/agents/known?id=private-live&id=private-sleep&id=public-live",
		"/api/v2/known-sessions?id=private-live&id=private-sleep&id=public-live",
	} {
		answer := dispatchRequest(t, rig.handler, http.MethodGet, query, nil, "bob")
		if answer.Code != http.StatusOK || strings.Contains(answer.Body.String(), "private") ||
			!strings.Contains(answer.Body.String(), "public title") {
			t.Errorf("outside viewer at %s got %d %s; want the public title alone", query, answer.Code, answer.Body.String())
		}
	}
}

func TestAgentReadsDiscardEndedMarksWithoutLosingHistory(t *testing.T) {
	t.Parallel()
	const stamp = "2026-12-22T08:09:10.123456789Z"
	const id = "ses-suspend-accept"
	const title = "marked-only-session-title"
	rig := newStatesRig(t,
		map[string]any{"session_id": id, "title": title, "projects": []string{}, "state": "suspended", "marked_at": stamp, "owner": testMarkOwner},
		statesSession("ses-neighbor", statesSeen),
	)
	rig.served.deps.MarkOwners = marks.Owners{testMarkOwner: {}}
	rig.served.deps.ReadMark = readTestMark(t, id, native.MarkStateStands)
	states := []string{"/api/v1/agents/states?id=", "/api/v2/agents/states?id="}
	known := []string{"/api/v1/agents/known?id=", "/api/v2/known-sessions?id="}
	reads := []string{"/api/v1/agents"}
	for _, prefix := range append(states, known...) {
		reads = append(reads, prefix+id+"&id=ses-neighbor")
	}
	check := func(path string, showTitle, showID bool) {
		t.Helper()
		answer := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "alice")
		body := answer.Body.String()
		if answer.Code != http.StatusOK || strings.Contains(body, title) != showTitle ||
			strings.Contains(body, id) != showID || !strings.Contains(body, "ses-neighbor") {
			t.Errorf("%s: %d %s; want title=%t and marked ID=%t, with the ordinary neighbor", path, answer.Code, body, showTitle, showID)
		}
		if strings.Contains(path, "/states?") && strings.Contains(body, `"state":"suspended"`) != showTitle {
			t.Errorf("%s: %s; suspended state should only accompany a confirmed mark", path, body)
		}
	}
	for _, path := range reads {
		check(path, true, true)
	}
	rig.served.deps.ReadMark = readTestMark(t, id, native.MarkStateEnded)
	for _, path := range reads {
		check(path, false, false)
	}
	rig.served.deps.ReadMark = readTestMark(t, id, native.MarkStateStands)
	rig.change(t, sessionSet(id, "owner", ""))
	for _, path := range reads {
		check(path, false, false)
	}
	seedExec(t, rig.served.deps.Store, "a historical conversation", `insert into messages (issue_key, author, body, target)
		values (null, '{"kind":"user","id":"alice"}', 'Are you still there?', 'session:ses-suspend-accept')`)
	for _, prefix := range known {
		check(prefix+id+"&id=ses-neighbor", false, true)
	}
}

func TestAgentReadsNeverExposeDirectMarkDisplayFields(t *testing.T) {
	t.Parallel()
	const id = "ses_73a1e4b92c63"
	const stamp = "2026-12-22T08:09:10.123456789Z"
	rig := newStatesRig(t, map[string]any{
		"session_id": id, "title": "roster title", "host": "roster host",
		"state": "suspended", "marked_at": stamp, "projects": []string{"PRIV"}, "owner": testMarkOwner,
	})
	createTestProject(t, rig.handler, "PRIV")
	seedExec(t, rig.served.deps.Store, "only Alice can see the private project", `update projects set owner = 'alice', visibility = 'private' where key = 'PRIV'`)
	seedExec(t, rig.served.deps.Store, "the sessions' projects filled", `insert into session_projects_filled default values`)
	key := createTestIssue(t, rig.handler, "OPEN", "One issue")
	rig.listener.mu.Lock()
	rig.listener.interests[id] = []string{issueSubscriberBase(key) + ".>"}
	rig.listener.mu.Unlock()
	reader, bucket := openTestMarkStore(t)
	putTestMark(t, bucket, testMarkOwner, id, testMark(t, native.MarkStateStands))
	rig.served.deps.MarkOwners = marks.Owners{testMarkOwner: {}}
	rig.served.deps.ReadMark = reader.Read
	subscribers := "/api/v1/issues/" + key + "/subscribers"
	for _, route := range []string{
		"/api/v1/agents", "/api/v1/agents/states?id=" + id, "/api/v2/agents/states?id=" + id,
		"/api/v1/agents/known?id=" + id, "/api/v2/known-sessions?id=" + id,
		subscribers,
	} {
		answer := dispatchRequest(t, rig.handler, http.MethodGet, route, nil, "alice")
		body := answer.Body.String()
		if answer.Code != http.StatusOK || !strings.Contains(body, "roster title") ||
			strings.Contains(body, "direct mark title") || strings.Contains(body, "direct mark host") ||
			strings.Contains(body, `"owner":"`+testMarkOwner+`"`) {
			t.Errorf("%s: %d %s; want the roster title and no direct mark fields", route, answer.Code, body)
		}
		barred := dispatchRequest(t, rig.handler, http.MethodGet, route, nil, "bob")
		if body := barred.Body.String(); barred.Code != http.StatusOK || strings.Contains(body, "roster title") ||
			strings.Contains(body, "roster host") || strings.Contains(body, "direct mark title") || strings.Contains(body, "direct mark host") {
			t.Errorf("barred viewer at %s: %d %s; want no private display fields", route, barred.Code, body)
		}
	}
	putTestMark(t, bucket, testMarkOwner, id, testMark(t, native.MarkStateEnded))
	answer := dispatchRequest(t, rig.handler, http.MethodGet, subscribers, nil, "alice")
	if body := answer.Body.String(); answer.Code != http.StatusOK || strings.Contains(body, "roster title") || !strings.Contains(body, id) {
		t.Errorf("after mark end, subscribers: %d %s; want the saved interest without a title", answer.Code, body)
	}
}

func TestPublicActivityDoesNotExposeCurrentPrivateRosterFields(t *testing.T) {
	t.Parallel()
	const stamp = "2026-12-22T08:09:10.123456789Z"
	rig := newStatesRig(t,
		map[string]any{"session_id": "private-busy", "title": "live-private-title", "host": "live-private-host", "projects": []string{"PRIV"}, "state": "live"},
		map[string]any{"session_id": "private-sleep", "title": "suspended-private-title", "host": "suspended-private-host", "projects": []string{"PRIV"}, "state": "suspended", "marked_at": stamp, "owner": testMarkOwner},
		map[string]any{"session_id": "public-live", "title": "ordinary-public-title", "host": "ordinary-public-host", "projects": []string{"OPEN"}, "state": "live"},
	)
	createTestProject(t, rig.handler, "PRIV")
	key := createTestIssue(t, rig.handler, "OPEN", "Public subscriptions")
	seedExec(t, rig.served.deps.Store, "the private project and previous public activity", `
		update projects set owner = 'alice', visibility = 'private' where key = 'PRIV';
		insert into session_projects_filled default values;
		insert into session_projects (session_id, project_key)
		values ('private-busy', 'OPEN'), ('private-sleep', 'OPEN')`)
	rig.listener.mu.Lock()
	for _, id := range []string{"private-busy", "private-sleep", "public-live"} {
		rig.listener.interests[id] = []string{issueSubscriberBase(key) + ".>"}
	}
	rig.listener.mu.Unlock()
	rig.served.deps.MarkOwners = marks.Owners{testMarkOwner: {}}
	rig.served.deps.ReadMark = readTestMark(t, "private-sleep", native.MarkStateStands)
	const ids = "?id=private-busy&id=private-sleep&id=public-live"
	for _, route := range []struct {
		path          string
		host          bool
		historicalIDs bool
	}{
		{"/api/v1/agents", true, false}, {"/api/v2/agents", true, false},
		{"/api/v1/agents/states" + ids, true, false}, {"/api/v2/agents/states" + ids, true, false},
		{"/api/v1/agents/known" + ids, false, true}, {"/api/v2/known-sessions" + ids, false, true},
		{"/api/v1/issues/" + key + "/subscribers", false, true},
		{"/api/v2/issues/" + key + "/subscribers", false, true},
	} {
		allowed := dispatchRequest(t, rig.handler, http.MethodGet, route.path, nil, "alice")
		outside := dispatchRequest(t, rig.handler, http.MethodGet, route.path, nil, "bob")
		a, b := allowed.Body.String(), outside.Body.String()
		if allowed.Code != http.StatusOK || outside.Code != http.StatusOK || !strings.Contains(b, "ordinary-public-title") {
			t.Fatalf("%s: Alice %d %s; Bob %d %s; want an ordinary public row", route.path, allowed.Code, a, outside.Code, b)
		}
		for _, word := range []string{"live-private-title", "suspended-private-title", "live-private-host", "suspended-private-host"} {
			if ((route.host || strings.HasSuffix(word, "-title")) && !strings.Contains(a, word)) || strings.Contains(b, word) {
				t.Errorf("%s: Alice %s; Bob %s; project access must decide who sees %q", route.path, a, b, word)
			}
		}
		if strings.Contains(b, `"state":"suspended"`) ||
			strings.Contains(b, `"session_id":"private-busy"`) != route.historicalIDs ||
			strings.Contains(b, `"session_id":"private-sleep"`) != route.historicalIDs {
			t.Errorf("%s: Bob %s; want no current private state and historical IDs=%t", route.path, b, route.historicalIDs)
		}
	}
}

func TestStoredRosterRefreshCannotAuthorizeOlderPrivateFields(t *testing.T) {
	t.Parallel()
	const id = "ses-scope-changes"
	rig := newStatesRig(t, map[string]any{"session_id": id, "title": "Old private title", "projects": []string{"PRIV"}})
	createTestProject(t, rig.handler, "PRIV", "OPEN")
	seedExec(t, rig.served.deps.Store, "private project and completed project backfill", `
		update projects set owner = 'alice', visibility = 'private' where key = 'PRIV';
		insert into session_projects_filled default values`)
	read := func() rosterCandidate {
		t.Helper()
		roster, err := rig.served.readRouteRoster(context.Background())
		if err != nil || len(roster.sessions) != 1 || roster.sessions[0].Projects == nil {
			t.Fatalf("read roster: %v, %v", roster.sessions, err)
		}
		return rosterCandidate{ID: id, Projects: roster.sessions[0].Projects}
	}
	private := read()
	rig.change(t, func(_ []map[string]any) []map[string]any {
		return []map[string]any{{"session_id": id, "title": "New public title", "projects": []string{"OPEN"}}}
	})
	public := read()
	ctx := withHeldViewer(context.Background(), model.Viewer{Open: true, AnyPrivate: true, Sees: []string{"OPEN"}})
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/agents", nil)
	for _, tc := range []struct {
		snapshot rosterCandidate
		fields   bool
	}{{private, false}, {public, true}} {
		got, err := rig.served.visibleRosterFields(request, []rosterCandidate{tc.snapshot})
		fields, identity := got[id]
		if err != nil || !identity || fields != tc.fields {
			t.Errorf("snapshot scope %v, stored scope %v: identity=%t current fields=%t error=%v; want identity and fields=%t",
				*tc.snapshot.Projects, *public.Projects, identity, fields, err, tc.fields)
		}
	}
}

func TestPublicIssueKeepsClaimWithoutPrivateRosterState(t *testing.T) {
	t.Parallel()
	const id = "ses-private-claim"
	rig := newStatesRig(t, map[string]any{
		"session_id": id, "title": "Private claimant", "projects": []string{"PRIV", "TEST"},
		"state": "suspended", "marked_at": "2026-12-22T08:09:10Z", "roles": []string{"private-reviewer"}, "owner": testMarkOwner,
		"last_seen": statesSeen,
	})
	rig.served.deps.MarkOwners = marks.Owners{testMarkOwner: {}}
	rig.served.deps.ReadMark = readTestMark(t, id, native.MarkStateStands)
	createTestProject(t, rig.handler, "PRIV")
	key := routedIssueKey(t, rig.handler, "role:private-reviewer")
	// The claimed issue is never takeable, so the Board's takeable list reads this unclaimed one.
	unclaimed := routedIssueKey(t, rig.handler, "role:private-reviewer")
	seedExec(t, rig.served.deps.Store, "the session acted in TEST, but PRIV is private", `
		update projects set owner = 'alice', visibility = 'private' where key = 'PRIV';
		insert into session_projects_filled default values;
		insert into session_projects (session_id, project_key)
		values ('ses-private-claim', 'TEST') on conflict do nothing`)
	claimed := bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": claimActorBody(id, id),
	})
	if claimed.Code != http.StatusOK {
		t.Fatalf("claim the public issue: %d %s", claimed.Code, claimed.Body.String())
	}
	ask := openAskAs(t, rig.handler, key, "ses-asker", "Is review ready?")
	for _, current := range []struct{ state, reach string }{{"suspended", "holder_unresponsive"}, {"live", "live"}} {
		if current.state == "live" {
			rig.change(t, sessionSet(id, "state", "live"))
		}
		for _, route := range []struct {
			path, identity string
			hasClaimState  bool
		}{
			{"/api/v1/issues/" + key, `"id":"` + id + `"`, true},
			{"/api/v2/issues/" + key + "?include=reach", `"id":"` + id + `"`, true},
			{"/api/v1/issues?project=TEST", `"key":"` + key + `"`, false},
			{"/api/v1/inbox?project=TEST", `"id":"` + ask + `"`, false},
			{"/api/v2/asks/" + ask + "?include=thread", `"id":"` + ask + `"`, false},
		} {
			inside := dispatchRequest(t, rig.handler, http.MethodGet, route.path, nil, "alice")
			outside := dispatchRequest(t, rig.handler, http.MethodGet, route.path, nil, "bob")
			a, b := inside.Body.String(), outside.Body.String()
			if inside.Code != http.StatusOK || outside.Code != http.StatusOK || !strings.Contains(a, route.identity) || !strings.Contains(b, route.identity) {
				t.Errorf("%s (%s): Alice %d %s; Bob %d %s; expected the public record for both", route.path, current.state, inside.Code, a, outside.Code, b)
				continue
			}
			if !strings.Contains(a, `"route_status":"`+current.reach+`"`) || !strings.Contains(a, `"route_holder":"`+id+`"`) ||
				!strings.Contains(b, `"route_status":"unknown"`) || strings.Contains(b, `"route_holder":"`+id+`"`) ||
				strings.Contains(b, `"route_status":"`+current.reach+`"`) {
				t.Errorf("%s (%s): Alice %s; Bob %s; expected route details only for Alice", route.path, current.state, a, b)
			}
			if route.hasClaimState && (!strings.Contains(a, `"holder_state":"`+current.state+`"`) ||
				!strings.Contains(b, `"holder_state":"unknown"`) || strings.Contains(b, `"holder_state":"`+current.state+`"`)) {
				t.Errorf("%s (%s): Alice %s; Bob %s; expected claim state only for Alice", route.path, current.state, a, b)
			}
		}
		for _, filter := range []string{current.reach, "unknown"} {
			response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues?project=TEST&route_status="+filter, nil, "bob")
			if response.Code != http.StatusOK || strings.Contains(response.Body.String(), `"key":"`+key+`"`) != (filter == "unknown") {
				t.Errorf("Bob's %s filter: %d %s; only unknown should include the issue", filter, response.Code, response.Body.String())
			}
		}
		takeable := "/api/v2/issues?project=TEST&claim=takeable"
		inside := dispatchRequest(t, rig.handler, http.MethodGet, takeable, nil, "alice")
		outside := dispatchRequest(t, rig.handler, http.MethodGet, takeable, nil, "bob")
		a, b := inside.Body.String(), outside.Body.String()
		if inside.Code != http.StatusOK || outside.Code != http.StatusOK ||
			!strings.Contains(a, `"key":"`+unclaimed+`"`) || !strings.Contains(b, `"key":"`+unclaimed+`"`) {
			t.Errorf("%s (%s): Alice %d %s; Bob %d %s; expected the unclaimed issue for both", takeable, current.state, inside.Code, a, outside.Code, b)
		} else if !strings.Contains(a, `"route_status":"`+current.reach+`"`) || !strings.Contains(a, `"route_holder":"`+id+`"`) ||
			!strings.Contains(b, `"route_status":"unknown"`) || strings.Contains(b, `"route_holder":"`+id+`"`) ||
			strings.Contains(b, `"route_status":"`+current.reach+`"`) {
			t.Errorf("%s (%s): Alice %s; Bob %s; expected route details only for Alice", takeable, current.state, a, b)
		}
		for _, filter := range []string{current.reach, "unknown"} {
			response := dispatchRequest(t, rig.handler, http.MethodGet, takeable+"&sort=rank&route_status="+filter, nil, "bob")
			if response.Code != http.StatusOK || strings.Contains(response.Body.String(), `"key":"`+unclaimed+`"`) != (filter == "unknown") {
				t.Errorf("Bob's takeable %s filter: %d %s; only unknown should include the issue", filter, response.Code, response.Body.String())
			}
		}
	}
}

// A claim write keeps its decision for every caller, but its refusal says how the holder is
// doing only to a caller who may see the holder's current fields.
func TestAClaimRefusalShowsTheHoldersStateOnlyToAViewerWhoMaySeeIt(t *testing.T) {
	t.Parallel()
	const id = "ses-private-claim"
	seen := time.Now().Add(-time.Minute).UnixMilli()
	rig := newStatesRig(t, map[string]any{
		"session_id": id, "title": "Private claimant title", "projects": []string{"PRIV", "TEST"},
		"state": "suspended", "marked_at": "2026-12-22T08:09:10Z", "last_seen": seen, "owner": testMarkOwner,
	})
	rig.served.deps.MarkOwners = marks.Owners{testMarkOwner: {}}
	rig.served.deps.ReadMark = readTestMark(t, id, native.MarkStateStands)
	rig.listener.mu.Lock()
	rig.listener.registry = true
	rig.listener.mu.Unlock()
	createTestProject(t, rig.handler, "PRIV")
	key := createTestIssue(t, rig.handler, "TEST", "Public claimed issue")
	seedExec(t, rig.served.deps.Store, "the session acted in TEST, but PRIV is private", `
		update projects set owner = 'alice', visibility = 'private' where key = 'PRIV';
		insert into session_projects_filled default values;
		insert into session_projects (session_id, project_key)
		values ('ses-private-claim', 'TEST') on conflict do nothing`)
	if claimed := bearerRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": claimActorBody(id, "claim-time title"),
	}); claimed.Code != http.StatusOK {
		t.Fatalf("claim the public issue: %d %s", claimed.Code, claimed.Body.String())
	}
	for _, current := range []struct{ state, words string }{
		{"suspended", "is suspended"}, {"live", "is still running"}, {"unresponsive", "is unresponsive"},
	} {
		if current.state != "suspended" {
			rig.change(t, sessionSet(id, "state", current.state))
			rig.served.deps.ReadMark = readTestMark(t, id, native.MarkStateEnded)
		}
		for _, attempt := range []struct{ method, path string }{
			{http.MethodPost, "/api/v1/issues/" + key + "/claim"},
			{http.MethodPut, "/api/v2/issues/" + key + "/claim"},
		} {
			inside := dispatchRequest(t, rig.handler, attempt.method, attempt.path, map[string]any{}, "alice")
			outside := dispatchRequest(t, rig.handler, attempt.method, attempt.path, map[string]any{}, "bob")
			a, b := inside.Body.String(), outside.Body.String()
			if inside.Code != http.StatusConflict || outside.Code != http.StatusConflict ||
				!strings.Contains(a, id) || !strings.Contains(b, id) {
				t.Errorf("%s %s (%s): Alice %d %s; Bob %d %s; want both refused, naming the holder", attempt.method, attempt.path, current.state, inside.Code, a, outside.Code, b)
				continue
			}
			if !strings.Contains(a, current.words) {
				t.Errorf("%s %s (%s): Alice %s; want the holder's state, %q", attempt.method, attempt.path, current.state, a, current.words)
			}
			for _, word := range []string{"suspended", "running", "unresponsive", "Private claimant title", time.UnixMilli(seen).UTC().Format(time.RFC3339)} {
				if strings.Contains(b, word) {
					t.Errorf("%s %s (%s): Bob %s; a caller barred from PRIV must not read %q", attempt.method, attempt.path, current.state, b, word)
				}
			}
		}
	}
}

func claimedSessionIssue(t *testing.T, handler http.Handler, holder string) string {
	t.Helper()
	key := routedIssueKey(t, handler, "session:"+holder)
	if claimed := bearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": claimActorBody(holder, holder),
	}); claimed.Code != http.StatusOK {
		t.Fatalf("%s claims %s: %d %s", holder, key, claimed.Code, claimed.Body.String())
	}
	return key
}

func requireHolderRead(t *testing.T, handler http.Handler, name, key, holderState, routeStatus string, takeable bool) {
	t.Helper()
	read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
	body := read.Body.String()
	if read.Code != http.StatusOK || !strings.Contains(body, `"holder_state":"`+holderState+`"`) ||
		!strings.Contains(body, `"route_status":"`+routeStatus+`"`) {
		t.Errorf("%s: issue read %d %s; want holder_state %s and route_status %s", name, read.Code, body, holderState, routeStatus)
	}
	board := dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues?project=TEST&claim=takeable", nil, "alice")
	if board.Code != http.StatusOK || strings.Contains(board.Body.String(), `"key":"`+key+`"`) != takeable {
		t.Errorf("%s: takeable Board %d %s; want the issue listed=%t", name, board.Code, board.Body.String(), takeable)
	}
}

// Dispatch processes of one deployment can run with the suspended roster on and off at once, as
// during a rollout, and they share one stored listener answer. A process reads only an answer
// asked the way it asks.
func TestAProcessReadsOnlyAStoredRosterAskedAsItAsks(t *testing.T) {
	t.Parallel()
	const holder = "ses-asleep"
	enabledURL, enabledListener := newFakeListener(t, nil, []map[string]any{{
		"session_id": holder, "title": "Asleep", "state": "suspended", "marked_at": "2026-12-22T08:09:10Z", "owner": testMarkOwner,
		"last_seen": time.Now().Add(-2 * time.Hour).UnixMilli(), "projects": []string{"TEST"},
	}})
	enabledListener.listing = "complete"
	disabledURL, _ := newFakeListener(t, nil, []map[string]any{})
	enabled, database, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: enabledURL, suspendedRoster: true})
	served.deps.MarkOwners = marks.Owners{testMarkOwner: {}}
	served.deps.ReadMark = readTestMark(t, holder, native.MarkStateStands)
	disabled, _, _, _ := newRegisteredTestServer(t, testServerOptions{envoyURL: disabledURL, store: database})
	key := claimedSessionIssue(t, enabled, holder)

	requireHolderRead(t, enabled, "the enabled process", key, "suspended", "holder_unresponsive", false)
	requireHolderRead(t, disabled, "the disabled process after the enabled one stored its answer", key, "gone", "no_holder", true)
	expireStoredRoster(t, served)
	requireHolderRead(t, disabled, "the disabled process", key, "gone", "no_holder", true)
	requireHolderRead(t, enabled, "the enabled process after the disabled one stored its answer", key, "suspended", "holder_unresponsive", false)
}

// The listener leaves a standing mark off its list when it cannot read the mark or may not show
// it, so a holder missing from such a list may be suspended: its claim reads unknown, not gone,
// and the Board does not offer it.
func TestAHolderAPartialListingLeavesOutIsUnknownNotGone(t *testing.T) {
	t.Parallel()
	const holder = "ses-left-out"
	listenerURL, listener := newFakeListener(t, nil, []map[string]any{})
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listenerURL, suspendedRoster: true})
	key := claimedSessionIssue(t, handler, holder)
	for _, tc := range []struct {
		listing, holderState, routeStatus string
		takeable                          bool
	}{
		{"", "unknown", "unknown", false},
		{"partial", "unknown", "unknown", false},
		{"complete", "gone", "no_holder", true},
	} {
		listener.mu.Lock()
		listener.listing = tc.listing
		listener.mu.Unlock()
		expireStoredRoster(t, served)
		requireHolderRead(t, handler, "listing "+strconv.Quote(tc.listing), key, tc.holderState, tc.routeStatus, tc.takeable)
		for _, filter := range []string{"unknown", "no_holder"} {
			listed := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=TEST&route_status="+filter, nil, "alice")
			if listed.Code != http.StatusOK || strings.Contains(listed.Body.String(), `"key":"`+key+`"`) != (filter == tc.routeStatus) {
				t.Errorf("listing %q, route_status=%s: %d %s; want the issue only under %s", tc.listing, filter, listed.Code, listed.Body.String(), tc.routeStatus)
			}
		}
	}
}

func TestRouteReachAuthorizesOnlyTheSelectedHolders(t *testing.T) {
	t.Parallel()
	rosterRow := func(id string, roles ...string) map[string]any {
		row := statesSession(id, statesSeen, roles...)
		row["projects"] = []string{"OPEN"}
		return row
	}
	rig := newStatesRig(t, rosterRow("routed", "reviewer"), rosterRow("claimant"), rosterRow("unrelated"))
	createTestProject(t, rig.handler, "OPEN")
	ctx := withHeldViewer(context.Background(), model.Viewer{Open: true, Sees: []string{"OPEN"}})
	const role = "role:reviewer"
	roleRoute := role
	claim := model.IssueClaim{Actor: model.Actor{Kind: "session", ID: "claimant"}}
	detail := rig.served.issueRouteRoster(ctx, &roleRoute, &claim)
	if !detail.answered || len(detail.fieldsVisible) != 2 ||
		!detail.fieldsVisible["routed"] || !detail.fieldsVisible["claimant"] {
		t.Fatalf("issue detail authorized %v; want only its route and claim holders", detail.fieldsVisible)
	}
	directRoute, missingRoute := "session:routed", "session:missing"
	page, err := rig.served.readRouteRosterForViewer(ctx, &routeSelection{routes: slices.Values([]*string{&roleRoute, &directRoute, &missingRoute})})
	if err != nil || !page.answered || len(page.fieldsVisible) != 1 || !page.fieldsVisible["routed"] {
		t.Fatalf("the selected page authorized %v, error %v; want one distinct listed holder", page.fieldsVisible, err)
	}
	all, err := rig.served.readRouteRosterForViewer(ctx, nil)
	if err != nil || !all.answered || len(all.fieldsVisible) != 3 || !all.fieldsVisible["unrelated"] {
		t.Fatalf("the pre-pagination read authorized %v, error %v; want all three holders", all.fieldsVisible, err)
	}
}

type statesRig struct {
	handler  http.Handler
	served   *server
	listener *fakeListener
}

func newStatesRig(t *testing.T, sessions ...map[string]any) *statesRig {
	t.Helper()
	listenerURL, listener := newFakeListener(t, nil, sessions)
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listenerURL})
	return &statesRig{handler: handler, served: served, listener: listener}
}

func (rig *statesRig) change(t *testing.T, change func([]map[string]any) []map[string]any) {
	t.Helper()
	rig.listener.mu.Lock()
	rig.listener.sessions = change(rig.listener.sessions)
	rig.listener.mu.Unlock()
	expireStoredRoster(t, rig.served)
}

func (rig *statesRig) read(t *testing.T, target, ifNoneMatch string) *httptest.ResponseRecorder {
	t.Helper()
	return listRead(t, rig.handler, target, listReadOptions{etag: ifNoneMatch})
}

const statesSeen = int64(1_764_972_000_000)

const statesRole = "role-states-t"

func statesSession(id string, lastSeen int64, roles ...string) map[string]any {
	return map[string]any{
		"session_id": id, "title": "the session " + id, "dir": "/w/" + id, "machine_id": "listener-a",
		"host": "host-" + id, "roles": append([]string{}, roles...), "capabilities": []string{"steer"},
		"state": envoy.StateLive, "last_seen": lastSeen,
	}
}

func sessionsWith(session map[string]any) func([]map[string]any) []map[string]any {
	return func(sessions []map[string]any) []map[string]any { return append(sessions, session) }
}

func sessionsWithout(id string) func([]map[string]any) []map[string]any {
	return func(sessions []map[string]any) []map[string]any {
		return slices.DeleteFunc(sessions, func(session map[string]any) bool { return session["session_id"] == id })
	}
}

func sessionSet(id, key string, value any) func([]map[string]any) []map[string]any {
	return func(sessions []map[string]any) []map[string]any {
		for _, session := range sessions {
			if session["session_id"] == id {
				session[key] = value
			}
		}
		return sessions
	}
}

type statesAnswer struct {
	Items  []map[string]any `json:"items"`
	Total  int              `json:"total"`
	Limit  int              `json:"limit"`
	Offset int              `json:"offset"`
}

func (answer statesAnswer) sessionIDs() []string {
	ids := make([]string, len(answer.Items))
	for index, item := range answer.Items {
		ids[index], _ = item["session_id"].(string)
	}
	return ids
}

func (answer statesAnswer) item(id string) (map[string]any, bool) {
	index := slices.IndexFunc(answer.Items, func(item map[string]any) bool { return item["session_id"] == id })
	if index < 0 {
		return nil, false
	}
	return answer.Items[index], true
}

// TestTheStatesReadIsTheSameBytesAcrossAHeartbeat: two live sessions a page names by id register
// again 90 s on, well inside the listener's live window of five minutes, so each stays live. Once
// the stored copy of the listener's sessions has refreshed, a read naming the first read's tag is
// answered 304 with no body, and a plain read answers the first read's bytes. GET
// /api/v1/agents, which carries each session's last_seen, answers other bytes from the same copy,
// so the copy did refresh.
func TestTheStatesReadIsTheSameBytesAcrossAHeartbeat(t *testing.T) {
	t.Parallel()
	rig := newStatesRig(t, statesSession("ses-heart-a", statesSeen), statesSession("ses-heart-b", statesSeen+10_000))
	const target = "/api/v1/agents/states?id=ses-heart-a&id=ses-heart-b"
	first := rig.read(t, target, "")
	tag := listETagOf(t, first, "GET "+target)
	if ids := decodeBody[statesAnswer](t, first).sessionIDs(); !slices.Equal(ids, []string{"ses-heart-a", "ses-heart-b"}) {
		t.Fatalf("UNKNOWN: GET %s lists %v, want both sessions, so the heartbeat reaches no item", target, ids)
	}
	listed := rig.read(t, "/api/v1/agents", "")

	rig.change(t, func(sessions []map[string]any) []map[string]any {
		for _, session := range sessions {
			session["last_seen"] = session["last_seen"].(int64) + 90_000
		}
		return sessions
	})
	requireNotModified(t, rig.read(t, target, tag), tag, "GET "+target+" naming its tag after the heartbeat")
	if plain := rig.read(t, target, ""); !bytes.Equal(plain.Body.Bytes(), first.Body.Bytes()) {
		t.Errorf("GET %s answers other bytes after the heartbeat: %s", target, whereTheAnswerMoved(first.Body.Bytes(), plain.Body.Bytes()))
	}
	if relisted := rig.read(t, "/api/v1/agents", ""); bytes.Equal(relisted.Body.Bytes(), listed.Body.Bytes()) {
		t.Fatalf("UNKNOWN: GET /api/v1/agents answers the bytes it answered before the heartbeat, %s, so the stored copy "+
			"of the sessions did not refresh and the reads prove nothing", relisted.Body.String())
	}
}

// TestTheStatesReadChangesOnlyWithItsSessions: a change to a session the read names by id, or to
// the holder of a role it names, gives other bytes, so a read naming the tag of the answer before
// the change is answered 200 with the new answer under another tag; a change to a session the read
// does not name and that holds no named role gives the same bytes, so that read is answered 304.
// Every row's change shows in GET /api/v1/agents, read from the same stored copy, so a row whose
// copy did not refresh fails as UNKNOWN rather than passing on the old copy.
func TestTheStatesReadChangesOnlyWithItsSessions(t *testing.T) {
	t.Parallel()
	const (
		named     = "/api/v1/agents/states?id=ses-named-a&id=ses-named-b"
		roleAlone = "/api/v1/agents/states?role=" + statesRole
	)
	a := func() map[string]any { return statesSession("ses-named-a", statesSeen) }
	b := func() map[string]any { return statesSession("ses-named-b", statesSeen) }
	other := func() map[string]any { return statesSession("ses-other", statesSeen) }
	holder := func(id string) map[string]any { return statesSession(id, statesSeen, statesRole) }
	seeds := func(sessions ...func() map[string]any) func() []map[string]any {
		return func() []map[string]any {
			seeded := make([]map[string]any, len(sessions))
			for index, session := range sessions {
				seeded[index] = session()
			}
			return seeded
		}
	}
	lists := func(ids ...string) func(*testing.T, statesAnswer) {
		return func(t *testing.T, answer statesAnswer) {
			t.Helper()
			if got := answer.sessionIDs(); !slices.Equal(got, ids) {
				t.Errorf("the new answer lists %v, want %v", got, ids)
			}
		}
	}
	holds := func(id, key string, value any) func(*testing.T, statesAnswer) {
		return func(t *testing.T, answer statesAnswer) {
			t.Helper()
			if item, listed := answer.item(id); !listed || !reflect.DeepEqual(item[key], value) {
				t.Errorf("the new answer's item of %s is %v, want %s %v", id, item, key, value)
			}
		}
	}
	rows := []struct {
		name   string
		target string
		seed   func() []map[string]any
		change func([]map[string]any) []map[string]any
		moves  bool
		shows  func(*testing.T, statesAnswer)
	}{
		{name: "a named session joins", target: named, seed: seeds(a),
			change: sessionsWith(b()), moves: true, shows: lists("ses-named-a", "ses-named-b")},
		{name: "a named session leaves", target: named, seed: seeds(a, b),
			change: sessionsWithout("ses-named-b"), moves: true, shows: lists("ses-named-a")},
		{name: "a named session goes unresponsive", target: named, seed: seeds(a, b),
			change: sessionSet("ses-named-b", "state", envoy.StateUnresponsive), moves: true,
			shows: func(t *testing.T, answer statesAnswer) {
				t.Helper()
				holds("ses-named-b", "state", envoy.StateUnresponsive)(t, answer)
				holds("ses-named-b", "last_seen", float64(statesSeen))(t, answer)
				holds("ses-named-a", "last_seen", nil)(t, answer)
			}},
		{name: "a named session changes its title", target: named, seed: seeds(a, b),
			change: sessionSet("ses-named-b", "title", "a new title"), moves: true, shows: holds("ses-named-b", "title", "a new title")},
		{name: "a named session changes its roles", target: named, seed: seeds(a, b),
			change: sessionSet("ses-named-b", "roles", []string{"reviewer"}), moves: true, shows: holds("ses-named-b", "roles", []any{"reviewer"})},
		{name: "a named session changes its capabilities", target: named, seed: seeds(a, b),
			change: sessionSet("ses-named-b", "capabilities", []string{"aside", "steer"}), moves: true,
			shows: holds("ses-named-b", "capabilities", []any{"aside", "steer"})},
		{name: "a named session changes its dir", target: named, seed: seeds(a, b),
			change: sessionSet("ses-named-b", "dir", "/w/elsewhere"), moves: true, shows: holds("ses-named-b", "dir", "/w/elsewhere")},
		{name: "a named session changes its host", target: named, seed: seeds(a, b),
			change: sessionSet("ses-named-b", "host", "host-elsewhere"), moves: true, shows: holds("ses-named-b", "host", "host-elsewhere")},
		{name: "a named session's registration names a machine label", target: named, seed: seeds(a, b),
			change: sessionSet("ses-named-b", "machine_label", "example-devpods"), moves: true,
			shows: holds("ses-named-b", "machine_label", "example-devpods")},
		{name: "a session takes up a named role", target: "/api/v1/agents/states?id=ses-named-a&role=" + statesRole, seed: seeds(a, other),
			change: sessionSet("ses-other", "roles", []string{statesRole}), moves: true, shows: lists("ses-named-a", "ses-other")},
		{name: "the holder of a role named alone is replaced", target: roleAlone,
			seed: seeds(func() map[string]any { return holder("ses-holder-a") }),
			change: func(sessions []map[string]any) []map[string]any {
				return sessionsWith(holder("ses-holder-b"))(sessionsWithout("ses-holder-a")(sessions))
			},
			moves: true, shows: lists("ses-holder-b")},
		{name: "the last holder of a role named alone leaves", target: roleAlone,
			seed:   seeds(func() map[string]any { return holder("ses-holder-a") }, other),
			change: sessionsWithout("ses-holder-a"), moves: true, shows: lists()},
		{name: "a session the read does not name joins", target: named, seed: seeds(a, b), change: sessionsWith(other())},
		{name: "a session the read does not name leaves", target: named, seed: seeds(a, b, other), change: sessionsWithout("ses-other")},
		{name: "a session the read does not name goes unresponsive", target: named, seed: seeds(a, b, other),
			change: sessionSet("ses-other", "state", envoy.StateUnresponsive)},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newStatesRig(t, row.seed()...)
			first := rig.read(t, row.target, "")
			tag := listETagOf(t, first, "GET "+row.target)
			listed := rig.read(t, "/api/v1/agents", "")

			rig.change(t, row.change)
			after := rig.read(t, row.target, tag)
			if relisted := rig.read(t, "/api/v1/agents", ""); bytes.Equal(relisted.Body.Bytes(), listed.Body.Bytes()) {
				t.Fatalf("UNKNOWN: GET /api/v1/agents answers the bytes it answered before the change, %s, so the stored copy "+
					"of the sessions did not refresh and the row proves nothing", relisted.Body.String())
			}
			if !row.moves {
				requireNotModified(t, after, tag, "GET "+row.target+" naming the tag it had before the change")
				return
			}
			if after.Code != http.StatusOK || bytes.Equal(after.Body.Bytes(), first.Body.Bytes()) {
				t.Fatalf("GET %s naming the tag %s it had before the change answered %d %s, want 200 and other bytes than %s",
					row.target, tag, after.Code, after.Body.String(), first.Body.String())
			}
			if moved := after.Header().Get("ETag"); moved == tag || moved != bodyETag(after.Body.Bytes()) {
				t.Errorf("GET %s after the change carries ETag %q, want %s, the SHA-256 of the bytes it sent, and not the %s it had before",
					row.target, moved, bodyETag(after.Body.Bytes()), tag)
			}
			if row.shows != nil {
				row.shows(t, decodeBody[statesAnswer](t, after))
			}
		})
	}
}

// TestTheStatesReadOrdersBySessionID: three sessions whose last_seen order is not their id order
// answer in id order, at /api/v1 and at /api/v2 alike, with the same bytes; a session named by id
// that also holds a named role is listed once, and a session neither named nor holding a named role
// is not listed. Each item carries the nine fields of a state row and no other, so neither
// open_asks, last_activity nor the tmux_place the listener named reaches it; last_seen is null for
// a live session and the listener's number for an unresponsive one, and host is machine_id where
// the listener names none.
func TestTheStatesReadOrdersBySessionID(t *testing.T) {
	t.Parallel()
	one := statesSession("ses-order-1", statesSeen+300_000)
	one["tmux_place"] = json.RawMessage(tmuxPlaceWire)
	two := statesSession("ses-order-2", statesSeen+100_000, statesRole)
	two["state"] = envoy.StateUnresponsive
	three := statesSession("ses-order-3", statesSeen+200_000)
	delete(three, "host")
	unnamed := statesSession("ses-order-0", statesSeen+400_000)
	rig := newStatesRig(t, three, one, unnamed, two)

	query := url.Values{"id": {"ses-order-3", "ses-order-1", "ses-order-2"}, "role": {statesRole}}.Encode()
	fields := []string{"capabilities", "dir", "host", "last_seen", "machine_id", "roles", "session_id", "state", "title"}
	var answered []byte
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		target := prefix + "/agents/states?" + query
		response := rig.read(t, target, "")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status %d: %s", target, response.Code, response.Body.String())
		}
		answer := decodeBody[statesAnswer](t, response)
		if ids := answer.sessionIDs(); !slices.Equal(ids, []string{"ses-order-1", "ses-order-2", "ses-order-3"}) || answer.Total != 3 {
			t.Errorf("GET %s lists %v (total %d), want ses-order-1, ses-order-2, ses-order-3 once each (total 3)", target, ids, answer.Total)
		}
		if answer.Limit != 100 || answer.Offset != 0 {
			t.Errorf("GET %s answers limit %d and offset %d, want 100 and 0", target, answer.Limit, answer.Offset)
		}
		for _, item := range answer.Items {
			if keys := slices.Sorted(maps.Keys(item)); !slices.Equal(keys, fields) {
				t.Errorf("GET %s answers the item %v, want the fields %v alone", target, item, fields)
			}
		}
		for _, want := range []struct {
			id, key string
			value   any
		}{
			{"ses-order-1", "last_seen", nil},
			{"ses-order-1", "state", envoy.StateLive},
			{"ses-order-2", "last_seen", float64(statesSeen + 100_000)},
			{"ses-order-2", "state", envoy.StateUnresponsive},
			{"ses-order-2", "roles", []any{statesRole}},
			{"ses-order-3", "host", "listener-a"},
			{"ses-order-1", "host", "host-ses-order-1"},
		} {
			if item, listed := answer.item(want.id); !listed || !reflect.DeepEqual(item[want.key], want.value) {
				t.Errorf("GET %s answers the item %v for %s, want %s %v", target, item, want.id, want.key, want.value)
			}
		}
		if answered != nil && !bytes.Equal(answered, response.Body.Bytes()) {
			t.Errorf("GET %s answers %s, and /api/v1 answered %s", target, response.Body.String(), answered)
		}
		answered = response.Body.Bytes()
	}
}

// TestTheStatesReadRefusesABadQuery: at /api/v1 and at /api/v2, a read that names no value, more
// than 100 values in all, an empty value, or a value longer than knownSessionIDMax is 400
// INVALID_QUERY, its text opening with the parameter it names.
func TestTheStatesReadRefusesABadQuery(t *testing.T) {
	t.Parallel()
	rig := newStatesRig(t, statesSession("ses-refused", statesSeen))
	tooMany := url.Values{}
	for index := range 51 {
		tooMany.Add("id", fmt.Sprintf("ses-%d", index))
	}
	for index := range 50 {
		tooMany.Add("role", fmt.Sprintf("role-%d", index))
	}
	long := strings.Repeat("s", knownSessionIDMax+1)
	cases := []struct {
		name, query, names string
	}{
		{"no value", "", "id or role "},
		{"101 values", tooMany.Encode(), "id and role "},
		{"an empty id", "id=ses-refused&id=", "id "},
		{"an empty role", "id=ses-refused&role=", "role "},
		{"an id too long", "id=" + long, "id "},
		{"a role too long", "role=" + long, "role "},
	}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		for _, refused := range cases {
			target := prefix + "/agents/states"
			if refused.query != "" {
				target += "?" + refused.query
			}
			response := rig.read(t, target, "")
			if response.Code != http.StatusBadRequest {
				t.Errorf("%s: GET %s answered %d %s, want 400 INVALID_QUERY", refused.name, prefix+"/agents/states", response.Code, response.Body.String())
				continue
			}
			if code, text := refusalOf(t, response); code != apicode.InvalidQuery.Name() || !strings.HasPrefix(text, refused.names) {
				t.Errorf("%s: GET %s answered %s %q, want INVALID_QUERY naming %q", refused.name, prefix+"/agents/states", code, text, strings.TrimSpace(refused.names))
			}
		}
	}
}

// TestTheStatesReadAnswersTheListenersRefusals: the states read reads the copy GET
// /api/v1/agents lists, so it answers the same refusals: 503 ENVOY_UNAVAILABLE where Dispatch has
// no listener configured, and 503 ENVOY_REFILLING with the listener's Retry-After while the
// listener refills its list.
func TestTheStatesReadAnswersTheListenersRefusals(t *testing.T) {
	t.Parallel()
	const target = "/api/v1/agents/states?id=ses-refused"
	unconfigured := dispatchRequest(t, agentsHandler(t, ""), http.MethodGet, target, nil, "alice")
	if unconfigured.Code != http.StatusServiceUnavailable || !strings.Contains(unconfigured.Body.String(), `"code":"ENVOY_UNAVAILABLE"`) {
		t.Errorf("GET %s with no listener configured answered %d %s, want 503 ENVOY_UNAVAILABLE", target, unconfigured.Code, unconfigured.Body.String())
	}
	refilling := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { answerListRefilling(w, "7") }))
	testcleanup.Add(t, refilling.Close)
	requireEnvoyRefilling(t, dispatchRequest(t, agentsHandler(t, refilling.URL), http.MethodGet, target, nil, "alice"), "7")
}
