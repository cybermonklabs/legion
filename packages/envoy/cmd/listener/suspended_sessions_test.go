package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/topology"
)

const (
	rosterPath  = "/v1/sessions?include=suspended"
	rosterOwner = "legion"
	rosterStore = "roster-store"
	rosterID    = "11111111111111111111111111111111"
	rosterAt    = "2026-12-22T08:09:10.123456789Z"
)

type suspendedRosterFixture struct {
	marks, projects nats.KeyValue
	handler         http.Handler
}

func openSuspendedRoster(t *testing.T, d *listenerDeps) suspendedRosterFixture {
	t.Helper()
	js := d.client.JS()
	store, err := topology.SessionMarks(rosterStore)
	require.NoError(t, err)
	store.Stream.Replicas = 1
	_, err = js.AddStream(store.Stream)
	require.NoError(t, err)
	markBucket, err := js.KeyValue(native.MarksBucket)
	require.NoError(t, err)
	projectBucket, err := js.CreateKeyValue(&nats.KeyValueConfig{Bucket: native.FanoutBucket})
	require.NoError(t, err)
	d.suspendedRoster = true
	d.markOwners = marks.Owners{rosterOwner: {}}
	d.dispatchPrincipal = testDispatchPrincipal
	mux := http.NewServeMux()
	registerV1Routes(mux, d, "test-machine", logging.New("test"))
	return suspendedRosterFixture{marks: markBucket, projects: projectBucket, handler: mux}
}

func (f suspendedRosterFixture) complete(t *testing.T, owner, store string) {
	t.Helper()
	key, err := native.CompleteKey(owner)
	require.NoError(t, err)
	value, err := native.EncodeComplete(native.Complete{Store: store})
	require.NoError(t, err)
	_, err = f.marks.Put(key, value)
	require.NoError(t, err)
}

func rosterMark(t *testing.T) native.Mark {
	t.Helper()
	at, err := time.Parse(time.RFC3339Nano, rosterAt)
	require.NoError(t, err)
	return native.Mark{State: native.MarkStateStands, ID: rosterID, At: at, Host: "example-devpods", Title: "waiting"}
}

func (f suspendedRosterFixture) putMark(t *testing.T, owner, sessionID string, mark native.Mark) {
	t.Helper()
	key, err := native.MarkKey(owner, sessionID)
	require.NoError(t, err)
	value, err := native.EncodeMark(mark)
	require.NoError(t, err)
	_, err = f.marks.Put(key, value)
	require.NoError(t, err)
}

func (f suspendedRosterFixture) putProjects(t *testing.T, owner, sessionID, id string, projects ...string) {
	t.Helper()
	key, err := native.ProjectsKey(owner, sessionID)
	require.NoError(t, err)
	value, err := native.EncodeProjects(native.Projects{ID: id, Projects: projects})
	require.NoError(t, err)
	_, err = f.projects.Put(key, value)
	require.NoError(t, err)
}

func (f suspendedRosterFixture) get(t *testing.T, path, principal string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(testwait.Context(t), http.MethodGet, path, nil)
	if principal != "" {
		req = req.WithContext(withVerifiedPrincipal(req.Context(), principal))
	}
	response := httptest.NewRecorder()
	f.handler.ServeHTTP(response, req)
	return response
}

func rosterRows(t *testing.T, response *httptest.ResponseRecorder, status string, wantIDs ...string) []listenerwire.SessionInfo {
	t.Helper()
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, status, response.Header().Get("Envoy-Suspended-Listing"), response.Body.String())
	var rows []listenerwire.SessionInfo
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &rows))
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.SessionID)
	}
	if !slices.Equal(ids, wantIDs) {
		t.Fatalf("session IDs = %v, want %v, body %s", ids, wantIDs, response.Body)
	}
	return rows
}

func TestSessionListShowsStandingMarksAfterPresenceExpires(t *testing.T) {
	t.Parallel()
	d, clock := stalledSessionsRig(t)
	register(t, d, "asleep", session.SessionEntry{MachineID: "test-machine", Title: "before suspend", Projects: []string{"OUT"}})
	clock.advance(3 * time.Hour)
	d.sessions.PruneLapsed()
	register(t, d, "awake", session.SessionEntry{MachineID: "test-machine", Title: "running", Projects: []string{"OUT"}})
	f := openSuspendedRoster(t, d)
	f.complete(t, rosterOwner, rosterStore)
	f.putMark(t, rosterOwner, "asleep", rosterMark(t))
	f.putProjects(t, rosterOwner, "asleep", rosterID, "OUT")

	rosterRows(t, f.get(t, "/v1/sessions", ""), "", "awake")
	t.Run("visible", func(t *testing.T) {
		response := filteredQueryAtEdge(t, f.handler, rosterPath, "awake", "OUT")
		rows := rosterRows(t, response, "complete", "asleep", "awake")
		row := rows[0]
		if row.State != "suspended" || row.MarkedAt != rosterAt || row.Title != "waiting" || row.Host != "example-devpods" {
			t.Fatalf("suspended row = %+v", row)
		}
	})
	t.Run("hidden", func(t *testing.T) {
		response := filteredQueryAtEdge(t, f.handler, rosterPath, "awake", "OTHER")
		rosterRows(t, response, "complete")
	})
	_, presence := d.sessions.Lookup("asleep")
	require.Equal(t, session.Gone, presence)
}

func TestTheSuspendedListingSaysWhetherItLeftOutAStandingMark(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, completion, owner, mark, projects, query string
		listing                                        string
		ids                                            []string
	}{
		{name: "empty", completion: rosterStore, listing: "complete"},
		{name: "ended", completion: rosterStore, mark: "ended", listing: "complete"},
		{name: "projects missing", completion: rosterStore, mark: "stands", listing: "partial"},
		{name: "projects name a different mark", completion: rosterStore, mark: "stands", projects: "other ID", listing: "partial"},
		{name: "projects deleted", completion: rosterStore, mark: "stands", projects: "deleted", listing: "partial"},
		{name: "projects purged", completion: rosterStore, mark: "stands", projects: "purged", listing: "partial"},
		{name: "projects undecodable", completion: rosterStore, mark: "stands", projects: "undecodable", listing: "partial"},
		{name: "mark undecodable", completion: rosterStore, mark: "undecodable", listing: "partial"},
		{name: "owner complete in another store", completion: "other-store", mark: "stands", projects: "matching", listing: "partial", ids: []string{"asleep"}},
		{name: "owner complete missing", mark: "stands", projects: "matching", listing: "partial", ids: []string{"asleep"}},
		{name: "owner outside configuration", completion: rosterStore, owner: "other", mark: "stands", projects: "matching", listing: "complete", ids: []string{"asleep"}},
		{name: "ids exclude unknown mark", completion: rosterStore, mark: "undecodable", query: "&ids=other", listing: "complete"},
		{name: "ids exclude unavailable projects", completion: rosterStore, mark: "stands", query: "&ids=other", listing: "complete"},
		{name: "ids include unknown mark", completion: rosterStore, mark: "undecodable", query: "&ids=asleep", listing: "partial"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, _ := stalledSessionsRig(t)
			f := openSuspendedRoster(t, d)
			if tc.completion != "" {
				f.complete(t, rosterOwner, tc.completion)
			}
			owner := tc.owner
			if owner == "" {
				owner = rosterOwner
			}
			mark := rosterMark(t)
			switch tc.mark {
			case "stands":
				f.putMark(t, owner, "asleep", mark)
			case "ended":
				mark.State, mark.Reason = native.MarkStateEnded, native.MarkEndResumed
				f.putMark(t, owner, "asleep", mark)
			case "undecodable":
				value, err := native.EncodeMark(mark)
				require.NoError(t, err)
				key, err := native.MarkKey(owner, "asleep")
				require.NoError(t, err)
				_, err = f.marks.Put(key, value[:len(value)-1])
				require.NoError(t, err)
			}
			key, err := native.ProjectsKey(owner, "asleep")
			require.NoError(t, err)
			switch tc.projects {
			case "matching":
				f.putProjects(t, owner, "asleep", rosterID, "OUT")
			case "other ID":
				f.putProjects(t, owner, "asleep", "22222222222222222222222222222222", "OUT")
			case "deleted":
				f.putProjects(t, owner, "asleep", rosterID, "OUT")
				require.NoError(t, f.projects.Delete(key))
			case "purged":
				f.putProjects(t, owner, "asleep", rosterID, "OUT")
				require.NoError(t, f.projects.Purge(key))
			case "undecodable":
				value, err := native.EncodeProjects(native.Projects{ID: rosterID, Projects: []string{"OUT"}})
				require.NoError(t, err)
				_, err = f.projects.Put(key, value[:len(value)-1])
				require.NoError(t, err)
			}
			path := rosterPath + tc.query
			rosterRows(t, f.get(t, path, testDispatchPrincipal), tc.listing, tc.ids...)
			rosterRows(t, filteredQueryAtEdge(t, f.handler, path, "awake", "OUT"), tc.listing, tc.ids...)
			rosterRows(t, filteredQueryAtEdge(t, f.handler, path, "awake", "OTHER"), tc.listing)
		})
	}
}

func TestDispatchRosterOnlyUsesScopeFromBrokerRegistrations(t *testing.T) {
	t.Parallel()
	d, _ := stalledSessionsRig(t)
	register(t, d, "service", session.SessionEntry{MachineID: "test-machine"})
	register(t, d, "unscoped", session.SessionEntry{MachineID: "test-machine", BrokerToken: true})
	register(t, d, "scoped", session.SessionEntry{MachineID: "test-machine", BrokerToken: true, Projects: []string{"OUT"}})
	handler := sessionsHandler(d.clk(), d.registry, d.sessions, nil, nil, sessionListingOptions{dispatchPrincipal: testDispatchPrincipal})
	f := suspendedRosterFixture{handler: handler}
	rows := rosterRows(t, f.get(t, "/v1/sessions", testDispatchPrincipal), "", "scoped", "service", "unscoped")
	require.NotNil(t, rows[0].Projects)
	require.Equal(t, []string{"OUT"}, *rows[0].Projects)
	require.Nil(t, rows[1].Projects)
	require.NotNil(t, rows[2].Projects)
	require.Empty(t, *rows[2].Projects)
}

func TestSuspendedRosterPreservesRegistrationAndSurvivesUnavailableMarks(t *testing.T) {
	t.Parallel()
	d, clock := stalledSessionsRig(t)
	register(t, d, "session", session.SessionEntry{
		MachineID: "test-machine", MachineLabel: "cluster", Title: "registered title", Dir: "/workspace",
		Capabilities: []string{"steer"}, BrokerToken: true,
	})
	js := d.client.JS()
	roles, err := js.KeyValue(bus.RoleClaimBucket)
	require.NoError(t, err)
	_, err = roles.Put("reviewer", storedClaim(t, "session"))
	require.NoError(t, err)
	testwait.Eventually(t, "the role claim reaches the registry", func() bool {
		held, err := d.registry.RolesHeldBy("session")
		return err == nil && slices.Equal(held, []string{"reviewer"})
	})
	f := openSuspendedRoster(t, d)
	f.complete(t, rosterOwner, rosterStore)
	f.putMark(t, rosterOwner, "session", rosterMark(t))
	f.putProjects(t, rosterOwner, "session", rosterID)
	const path = rosterPath + ",unresponsive&dir=workspace"
	read := func(t *testing.T, listing string) listenerwire.SessionInfo {
		t.Helper()
		row := rosterRows(t, f.get(t, path, testDispatchPrincipal), listing, "session")[0]
		if row.Title != "registered title" || row.Dir != "/workspace" || row.MachineID != "test-machine" ||
			row.MachineLabel != "cluster" || !slices.Equal(row.Roles, []string{"reviewer"}) ||
			!slices.Equal(row.Capabilities, []string{"steer"}) || row.LastSeen == 0 {
			t.Errorf("registration metadata lost: %+v", row)
		}
		return row
	}
	if row := read(t, "complete"); row.State != "suspended" || row.MarkedAt != rosterAt || row.Owner != rosterOwner {
		t.Errorf("marked registration: %+v", row)
	}
	clock.advance(90 * time.Second)
	if row := read(t, "complete"); row.State != "suspended" || row.MarkedAt != rosterAt || row.Owner != rosterOwner {
		t.Errorf("marked unresponsive registration: %+v", row)
	}
	require.NoError(t, js.DeleteStream("KV_"+native.MarksBucket))
	if row := read(t, "partial"); row.State != "unresponsive" || row.MarkedAt != "" || row.Owner != "" {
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
	f := openSuspendedRoster(t, d)
	f.complete(t, rosterOwner, rosterStore)
	f.putMark(t, rosterOwner, "session", rosterMark(t))
	f.putProjects(t, rosterOwner, "session", rosterID, "OUT")
	for _, filter := range []string{"", "&title=waiting"} {
		row := rosterRows(t, f.get(t, rosterPath+filter, testDispatchPrincipal), "complete", "session")[0]
		if row.State != "suspended" || row.Title != "waiting" || row.Host != "example-devpods" || row.Dir != "" {
			t.Errorf("%q: %+v, want only the mark's own fields", filter, row)
		}
	}
	for _, filter := range []string{"&title=registration-private-title", "&dir=private-registration"} {
		rosterRows(t, f.get(t, rosterPath+filter, testDispatchPrincipal), "complete")
	}
}

func TestSuspendedRosterNamesTheMarkOwnerOnlyToDispatch(t *testing.T) {
	t.Parallel()
	d, _ := stalledSessionsRig(t)
	register(t, d, "awake", session.SessionEntry{MachineID: "test-machine", BrokerToken: true, Projects: []string{"OUT"}})
	f := openSuspendedRoster(t, d)
	f.complete(t, rosterOwner, rosterStore)
	f.putMark(t, rosterOwner, "asleep", rosterMark(t))
	f.putProjects(t, rosterOwner, "asleep", rosterID, "OUT")

	dispatch := f.get(t, rosterPath, testDispatchPrincipal)
	rows := rosterRows(t, dispatch, "complete", "asleep", "awake")
	require.Equal(t, "legion", rows[0].Owner, dispatch.Body.String())
	require.NotNil(t, rows[0].Projects)
	require.Equal(t, []string{"OUT"}, *rows[0].Projects)
	require.Empty(t, rows[1].Owner)

	other := filteredQueryAtEdge(t, f.handler, rosterPath, "awake", "OUT")
	rosterRows(t, other, "complete", "asleep", "awake")
	require.NotContains(t, other.Body.String(), `"owner":`)
	require.NotContains(t, other.Body.String(), `"projects":`)
}

func TestASuspendedRowKeepsTheContractsBoundsAndItsVerifiedProjects(t *testing.T) {
	t.Parallel()
	d, _ := stalledSessionsRig(t)
	f := openSuspendedRoster(t, d)
	f.complete(t, rosterOwner, rosterStore)
	mark := rosterMark(t)
	mark.Title = strings.Repeat("é", 128)
	mark.Host = strings.Repeat("h", 64)
	f.putMark(t, rosterOwner, "asleep", mark)
	projects := make([]string, 0, 64)
	for first := 'A'; first <= 'H'; first++ {
		for second := 'A'; second <= 'H'; second++ {
			projects = append(projects, string([]rune{first, second}))
		}
	}
	f.putProjects(t, rosterOwner, "asleep", rosterID, projects...)
	row := rosterRows(t, f.get(t, rosterPath, testDispatchPrincipal), "complete", "asleep")[0]
	require.Equal(t, mark.Title, row.Title)
	require.Equal(t, mark.Host, row.Host)
	require.NotNil(t, row.Projects)
	require.Equal(t, projects, *row.Projects)
}
