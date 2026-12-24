package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	nats "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestSessionListShowsStandingMarksAfterPresenceExpires(t *testing.T) {
	t.Parallel()
	d, clock := stalledSessionsRig(t)
	register(t, d, "asleep", session.SessionEntry{MachineID: "test-machine", Title: "before suspend", Projects: []string{"OUT"}})
	clock.advance(3 * time.Hour)
	d.sessions.PruneLapsed()
	register(t, d, "awake", session.SessionEntry{MachineID: "test-machine", Title: "running", Projects: []string{"OUT"}})
	register(t, d, "no-project-live", session.SessionEntry{MachineID: "test-machine", BrokerToken: true})
	const markedAt = "2026-12-22T08:09:10.123456789Z"
	marks := fakeSessionMarks(t, map[string]string{
		"asleep":               `{"state":{"standing":{}},"marked_at":"` + markedAt + `","host":"example-devpods","title":"waiting","visibility":{"projects":["OUT"]}}`,
		"no-project-suspended": `{"state":{"standing":{}},"marked_at":"` + markedAt + `","title":"waiting without a project","visibility":{"projects":[]}}`,
		"unknown":              `{"state":{"standing":{}},"marked_at":"` + markedAt + `","host":"example-devpods","title":"hidden","visibility":{"unknown":{}}}`,
		"missing":              `{"state":{"standing":{}},"marked_at":"` + markedAt + `","host":"example-devpods","title":"hidden"}`,
		"oversized":            `{"state":{"standing":{}},"marked_at":"` + markedAt + `","host":"example-devpods","title":"` + strings.Repeat("é", 129) + `","visibility":{"projects":[]}}`,
	})
	handler := sessionsHandler(d.registry, d.sessions, nil, nil, sessionListingOptions{marks: marks.read})
	const path = "/v1/sessions?include=suspended"
	check := func(path, body string, want ...string) {
		t.Helper()
		var oldRows []struct {
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal([]byte(body), &oldRows); err != nil {
			t.Fatalf("an old reader cannot read GET %s: %v", path, err)
		}
		if len(oldRows) != len(want) {
			t.Fatalf("GET %s: %s; want ids %v", path, body, want)
		}
		for i, row := range oldRows {
			if row.SessionID != want[i] {
				t.Fatalf("GET %s: %s; want ids %v", path, body, want)
			}
		}
	}
	read := func(path string) string {
		t.Helper()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, response.Code, response.Body.String())
		}
		return response.Body.String()
	}
	check("/v1/sessions", read("/v1/sessions"), "awake", "no-project-live")
	body := read(path)
	check(path, body, "asleep", "awake", "no-project-live", "no-project-suspended")
	var rows []listenerwire.SessionInfo
	if err := json.Unmarshal([]byte(body), &rows); err != nil {
		t.Fatal(err)
	}
	if row := rows[0]; row.State != "suspended" || row.MarkedAt != markedAt || row.Title != "waiting" || row.Host != "example-devpods" {
		t.Fatalf("suspended row = %+v", row)
	}
	if rows[2].State != "live" || rows[3].State != listenerwire.SessionSuspended {
		t.Fatalf("the non-edge roster should show both no-project states: %s", body)
	}
	if _, presence := d.sessions.Lookup("asleep"); presence != session.Gone {
		t.Fatalf("mark changed the presence read to %s, want gone", presence)
	}
	for _, tc := range []struct {
		project string
		ids     []string
	}{
		{"OUT", []string{"asleep", "awake"}},
		{"OTHER", nil},
	} {
		response := filteredQueryAtEdge(t, handler, path, "awake", tc.project)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", tc.project, response.Code, response.Body.String())
		}
		check(path, response.Body.String(), tc.ids...)
	}
	marks.set("asleep", `{"state":{"ended":{"case":"a","n":1,"applied":{"stream_id":"source","seq":3},"at":"2026-12-22T12:00:00Z","snapshot":{}}},"marked_at":"`+markedAt+`","visibility":{"projects":["OUT"]}}`)
	check(path, read(path), "awake", "no-project-live", "no-project-suspended")
	marks.set("asleep", "")
	check(path, read(path), "awake", "no-project-live", "no-project-suspended")
}

// Dispatch reads a session missing from the list as gone only when the list says it left out no
// standing mark: one it could not read, one whose visibility is unknown, or one this caller may
// not see.
func TestTheSuspendedListingSaysWhetherItLeftOutAStandingMark(t *testing.T) {
	t.Parallel()
	d, _ := stalledSessionsRig(t)
	register(t, d, "awake", session.SessionEntry{MachineID: "test-machine", Title: "running", Projects: []string{"OUT"}})
	const listed = `{"state":{"standing":{}},"marked_at":"2026-12-22T08:09:10Z","title":"waiting","visibility":{"projects":["OUT"]}}`
	const ended = `{"state":{"ended":{"case":"a","n":1,"applied":{"stream_id":"source","seq":3},"at":"2026-12-22T12:00:00Z","snapshot":{}}},"visibility":{"projects":["OUT"]}}`
	marks := fakeSessionMarks(t, map[string]string{"asleep": listed})
	available := true
	handler := sessionsHandler(d.registry, d.sessions, nil, nil, sessionListingOptions{
		marks: func(ctx context.Context, ids []string) ([]suspendedRegistration, error) {
			if !available {
				return nil, errors.New("marks unavailable")
			}
			return marks.read(ctx, ids)
		},
	})
	listing := func(name string, response *httptest.ResponseRecorder, want string) {
		t.Helper()
		if response.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", name, response.Code, response.Body.String())
		}
		if got := response.Header().Get(listenerwire.SuspendedListingHeader); got != want {
			t.Errorf("%s: %s %q, want %q: %s", name, listenerwire.SuspendedListingHeader, got, want, response.Body.String())
		}
	}
	get := func(path string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		return response
	}
	const path = "/v1/sessions?include=unresponsive,suspended"
	listing("a list that asks for no marks", get("/v1/sessions?include=unresponsive"), "")
	listing("every standing mark listed", get(path), listenerwire.SuspendedListingComplete)
	marks.set("finished", ended)
	listing("an ended mark beside a listed one", get(path), listenerwire.SuspendedListingComplete)
	for name, record := range map[string]string{
		"unknown visibility": `{"state":{"standing":{}},"marked_at":"2026-12-22T08:09:10Z","visibility":{"unknown":{}}}`,
		"no visibility":      `{"state":{"standing":{}},"marked_at":"2026-12-22T08:09:10Z"}`,
		"no marked_at":       `{"state":{"standing":{}},"visibility":{"projects":["OUT"]}}`,
		"an unreadable mark": `{`,
	} {
		marks.set("left-out", record)
		listing(name, get(path), listenerwire.SuspendedListingPartial)
	}
	marks.set("left-out", "")
	listing("the left-out mark removed", get(path), listenerwire.SuspendedListingComplete)
	listing("a caller who may not see the mark", filteredQueryAtEdge(t, handler, path, "awake", "OTHER"), listenerwire.SuspendedListingPartial)
	available = false
	listing("marks that cannot be read", get(path), listenerwire.SuspendedListingPartial)
	off := sessionsHandler(d.registry, d.sessions, nil, nil, sessionListingOptions{})
	response := httptest.NewRecorder()
	off.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
	listing("a listener whose roster lists no marks", response, "")
}

func TestDispatchRosterOnlyUsesScopeFromBrokerRegistrations(t *testing.T) {
	t.Parallel()
	d, _ := stalledSessionsRig(t)
	register(t, d, "service", session.SessionEntry{MachineID: "test-machine"})
	register(t, d, "unscoped", session.SessionEntry{MachineID: "test-machine", BrokerToken: true})
	register(t, d, "scoped", session.SessionEntry{MachineID: "test-machine", BrokerToken: true, Projects: []string{"OUT"}})
	handler := sessionsHandler(d.registry, d.sessions, nil, nil, sessionListingOptions{dispatchPrincipal: testDispatchPrincipal})
	request := httptest.NewRequest(http.MethodGet, "/v1/sessions", nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request.WithContext(withVerifiedPrincipal(request.Context(), testDispatchPrincipal)))
	var rows []listenerwire.SessionInfo
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &rows) != nil || len(rows) != 3 {
		t.Fatalf("roster: %d %s", response.Code, response.Body.String())
	}
	if rows[0].SessionID != "scoped" || rows[0].Projects == nil || len(*rows[0].Projects) != 1 || (*rows[0].Projects)[0] != "OUT" {
		t.Errorf("the scoped broker registration lost its projects: %s", response.Body.String())
	}
	if rows[1].SessionID != "service" || rows[1].Projects != nil {
		t.Errorf("an unscoped service must not acquire a broker credential's empty project list: %s", response.Body.String())
	}
	if rows[2].SessionID != "unscoped" || rows[2].Projects == nil || len(*rows[2].Projects) != 0 {
		t.Errorf("the broker registration with no projects must carry an explicit empty list: %s", response.Body.String())
	}
}

func TestSuspendedRosterPreservesRegistrationAndSurvivesUnavailableMarks(t *testing.T) {
	t.Parallel()
	d, clock := stalledSessionsRig(t)
	register(t, d, "session", session.SessionEntry{
		MachineID: "test-machine", MachineLabel: "cluster", Title: "registered title", Dir: "/workspace",
		Capabilities: []string{"steer"}, BrokerToken: true,
	})
	roles, err := d.client.JS().KeyValue(bus.RoleClaimBucket)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := roles.Put("reviewer", storedClaim(t, "session")); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the role claim reaches the registry", func() bool {
		held, err := d.registry.RolesHeldBy("session")
		return err == nil && len(held) == 1 && held[0] == "reviewer"
	})
	const stamp = "2026-12-22T08:09:10.123456789Z"
	marks := fakeSessionMarks(t, map[string]string{
		"session": `{"state":{"standing":{}},"marked_at":"` + stamp + `","title":"mark title","visibility":{"projects":[]}}`,
	})
	bucketAvailable := true
	handler := sessionsHandler(d.registry, d.sessions, nil, nil, sessionListingOptions{
		marks: func(ctx context.Context, ids []string) ([]suspendedRegistration, error) {
			if !bucketAvailable {
				return nil, errors.New("marks unavailable")
			}
			return marks.read(ctx, ids)
		},
	})
	read := func() listenerwire.SessionInfo {
		t.Helper()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/v1/sessions?include=unresponsive,suspended", nil))
		var rows []listenerwire.SessionInfo
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &rows) != nil || len(rows) != 1 {
			t.Fatalf("roster: %d %s", response.Code, response.Body.String())
		}
		row := rows[0]
		if row.Title != "registered title" || row.Dir != "/workspace" || row.MachineID != "test-machine" ||
			row.MachineLabel != "cluster" || len(row.Roles) != 1 || row.Roles[0] != "reviewer" ||
			len(row.Capabilities) != 1 || row.Capabilities[0] != "steer" || row.LastSeen == 0 {
			t.Errorf("registration metadata lost: %+v", row)
		}
		return row
	}
	if row := read(); row.State != "suspended" || row.MarkedAt != stamp {
		t.Errorf("marked registration: %+v", row)
	}
	clock.advance(90 * time.Second)
	if row := read(); row.State != "suspended" || row.MarkedAt != stamp {
		t.Errorf("marked unresponsive registration: %+v", row)
	}
	bucketAvailable = false
	if row := read(); row.State != "unresponsive" || row.MarkedAt != "" {
		t.Errorf("registration without a readable marks bucket: %+v", row)
	}
}

func TestSuspendedRowDoesNotLendMarkScopeToUnknownRegistrationFields(t *testing.T) {
	t.Parallel()
	d, _ := stalledSessionsRig(t)
	register(t, d, "session", session.SessionEntry{
		MachineID: "listener", Title: "registration-private-title", Host: "registration-private-host",
		Dir: "/private-registration",
	})
	marks := fakeSessionMarks(t, map[string]string{
		"session": `{"state":{"standing":{}},"marked_at":"2026-12-22T08:09:10Z","title":"verified-title","host":"verified-host","visibility":{"projects":["OUT"]}}`,
	})
	handler := sessionsHandler(d.registry, d.sessions, nil, nil, sessionListingOptions{
		dispatchPrincipal: testDispatchPrincipal, marks: marks.read,
	})
	for _, row := range []struct {
		filter string
		count  int
	}{
		{"", 1}, {"&title=verified-title", 1}, {"&title=registration-private-title", 0}, {"&dir=private-registration", 0},
	} {
		request := httptest.NewRequest(http.MethodGet, "/v1/sessions?include=suspended"+row.filter, nil)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request.WithContext(withVerifiedPrincipal(request.Context(), testDispatchPrincipal)))
		var listed []listenerwire.SessionInfo
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &listed) != nil || len(listed) != row.count {
			t.Errorf("%q: %d %s; want %d matching marked rows", row.filter, response.Code, response.Body.String(), row.count)
			continue
		}
		if row.count == 1 && (listed[0].State != "suspended" || listed[0].Title != "verified-title" ||
			listed[0].Host != "verified-host" || listed[0].Dir != "") {
			t.Errorf("%q: %+v; want only the mark's own fields", row.filter, listed[0])
		}
	}
}

type sessionMarkFixture struct {
	records map[string]string
}

func fakeSessionMarks(t *testing.T, records map[string]string) sessionMarkFixture {
	t.Helper()
	return sessionMarkFixture{records: records}
}

func (f sessionMarkFixture) set(id, record string) {
	if record == "" {
		delete(f.records, id)
	} else {
		f.records[id] = record
	}
}

func (f sessionMarkFixture) read(ctx context.Context, ids []string) ([]suspendedRegistration, error) {
	store := sessionMarkStore{
		keys: func(_ context.Context, bucket, filter string) ([]string, error) {
			if bucket != "envoy_session_marks" || filter != "mark.>" {
				return nil, errors.New("unexpected mark enumeration")
			}
			keys := make([]string, 0, len(f.records))
			for id := range f.records {
				keys = append(keys, "mark."+id)
			}
			return keys, nil
		},
		request: func(_ context.Context, subject string, _ []byte) (*nats.Msg, error) {
			id, ok := strings.CutPrefix(subject, "$JS.API.DIRECT.GET.KV_envoy_session_marks.$KV.envoy_session_marks.mark.")
			if !ok {
				return nil, errors.New("unexpected mark lookup subject")
			}
			reply := nats.NewMsg("reply")
			reply.Header.Set("Nats-Time-Stamp", "2026-12-22T09:10:11.987654321Z")
			if body, found := f.records[id]; found {
				reply.Data = []byte(body)
			} else {
				reply.Header.Set("Status", "404")
			}
			return reply, nil
		},
	}
	return store.list(ctx, ids)
}
