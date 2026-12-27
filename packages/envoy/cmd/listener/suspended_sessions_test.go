package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	nats "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// sessionMark is a standing mark.<sid> as native.EncodeMarkRecord writes it: the shared vectors'
// writer fields, marked at 2026-12-22T08:09:10Z, after each change.
func sessionMark(t *testing.T, changes ...func(*native.MarkRecord)) string {
	t.Helper()
	record := native.MarkRecord{
		Owner: "legion", Actor: "actor-7", BindingGeneration: 2, N: 3,
		PublicationID: "0f1e2d3c4b5a69788796a5b4c3d2e1f0", Lane: native.OwnerWakePrefix + "legion",
		Source:   native.MarkPosition{StreamID: "NOTIF7a1Qx", Seq: 120},
		MarkedAt: time.Date(2026, 12, 22, 8, 9, 10, 0, time.UTC),
		Version:  4, Term: native.MarkTerm{Counter: 5, StreamID: "FANOUT5c2W"},
	}
	for _, change := range changes {
		change(&record)
	}
	encoded, err := native.EncodeMarkRecord(record)
	if err != nil {
		t.Fatalf("the native contract refuses the test's mark record: %v", err)
	}
	return string(encoded)
}

func markTime(text string) func(*native.MarkRecord) {
	return func(record *native.MarkRecord) {
		at, err := time.Parse(time.RFC3339Nano, text)
		if err != nil {
			panic(err)
		}
		record.MarkedAt = at
	}
}

func markTitle(title string) func(*native.MarkRecord) {
	return func(record *native.MarkRecord) { record.Title = &title }
}

func markHost(host string) func(*native.MarkRecord) {
	return func(record *native.MarkRecord) { record.Host = &host }
}

func markProjects(projects ...string) func(*native.MarkRecord) {
	return func(record *native.MarkRecord) {
		record.StoredVisibility = &native.Visibility{Known: true, Projects: append([]string{}, projects...)}
	}
}

func markVisibilityUnknown(record *native.MarkRecord) {
	record.StoredVisibility = &native.Visibility{}
}

// markEnded ends the record as the shared vector "an ended mark with its snapshot" does.
func markEnded(record *native.MarkRecord) {
	record.Ended = &native.MarkEnded{
		Case: native.MarkEndCaseA, N: record.N, Applied: native.MarkPosition{StreamID: "NOTIF7a1Qx", Seq: 140},
		At: time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC), Snapshot: native.MarkPosition{StreamID: "CTXREC3b9K", Seq: 77},
	}
}

// refusedSessionMark changes one field of a canonical mark and checks that the native contract
// refuses the result, so each such row is left out for the reason it names.
func refusedSessionMark(t *testing.T, canonical, before, after string) string {
	t.Helper()
	if strings.Count(canonical, before) != 1 {
		t.Fatalf("%q is not in the canonical mark exactly once: %s", before, canonical)
	}
	refused := strings.Replace(canonical, before, after, 1)
	if _, err := native.DecodeMarkRecord([]byte(refused)); err == nil {
		t.Fatalf("the native contract reads %s, which the test needs refused", refused)
	}
	return refused
}

const (
	markDirectGet   = "$JS.API.DIRECT.GET.KV_envoy_session_marks.$KV.envoy_session_marks.mark."
	markLeaderGet   = "$JS.API.STREAM.MSG.GET.KV_envoy_session_marks"
	markLeaderIndex = "$JS.API.STREAM.INFO.KV_envoy_session_marks"
	markSubject     = "$KV.envoy_session_marks.mark."
)

// directMarkReply answers a direct get as a copy holding body does: 404 where it holds none.
func directMarkReply(body string, found bool) *nats.Msg {
	reply := nats.NewMsg("reply")
	reply.Header.Set("Nats-Time-Stamp", "2026-12-22T09:10:11.987654321Z")
	if found {
		reply.Data = []byte(body)
	} else {
		reply.Header.Set("Status", "404")
	}
	return reply
}

// leaderMarkReply answers the stream leader's read of one mark, whose session read names: its
// last message where read gives one, a delete marker where it gives deleted, and otherwise no
// message, which the leader's index of that subject lists where listed is true.
func leaderMarkReply(subject string, request []byte, read func(id string) (body string, deleted, listed bool)) (*nats.Msg, error) {
	var asked struct {
		LastFor string `json:"last_by_subj"`
		Filter  string `json:"subjects_filter"`
	}
	if err := json.Unmarshal(request, &asked); err != nil {
		return nil, err
	}
	reply := nats.NewMsg("reply")
	switch subject {
	case markLeaderGet:
		id, ok := strings.CutPrefix(asked.LastFor, markSubject)
		if !ok {
			return nil, errors.New("unexpected leader read of " + asked.LastFor)
		}
		body, deleted, _ := read(id)
		var answer any
		switch {
		case deleted:
			answer = map[string]any{"message": map[string]any{"hdrs": []byte("NATS/1.0\r\nKV-Operation: DEL\r\n\r\n")}}
		case body != "":
			answer = map[string]any{"message": map[string]any{"data": []byte(body)}}
		default:
			answer = map[string]any{"error": map[string]any{"code": 404, "err_code": 10037, "description": "no message found"}}
		}
		data, err := json.Marshal(answer)
		reply.Data = data
		return reply, err
	case markLeaderIndex:
		id, ok := strings.CutPrefix(asked.Filter, markSubject)
		if !ok {
			return nil, errors.New("unexpected leader index read of " + asked.Filter)
		}
		state := map[string]any{"messages": 0}
		total := 0
		if _, _, listed := read(id); listed {
			state, total = map[string]any{"messages": 1, "subjects": map[string]int{asked.Filter: 1}}, 1
		}
		data, err := json.Marshal(map[string]any{"total": total, "state": state, "cluster": map[string]any{"leader": "n1"}})
		reply.Data = data
		return reply, err
	}
	return nil, errors.New("unexpected mark lookup subject " + subject)
}

func TestSessionListShowsStandingMarksAfterPresenceExpires(t *testing.T) {
	t.Parallel()
	d, clock := stalledSessionsRig(t)
	register(t, d, "asleep", session.SessionEntry{MachineID: "test-machine", Title: "before suspend", Projects: []string{"OUT"}})
	clock.advance(3 * time.Hour)
	d.sessions.PruneLapsed()
	register(t, d, "awake", session.SessionEntry{MachineID: "test-machine", Title: "running", Projects: []string{"OUT"}})
	register(t, d, "no-project-live", session.SessionEntry{MachineID: "test-machine", BrokerToken: true})
	const markedAt = "2026-12-22T08:09:10.123456789Z"
	// The contract's title bound is 256 bytes: a 256-byte title is read, one past it refused.
	atBound := sessionMark(t, markTime(markedAt), markHost("example-devpods"), markTitle(strings.Repeat("é", 128)), markProjects())
	marks := fakeSessionMarks(t, map[string]string{
		"asleep":               sessionMark(t, markTime(markedAt), markHost("example-devpods"), markTitle("waiting"), markProjects("OUT")),
		"no-project-suspended": sessionMark(t, markTime(markedAt), markTitle("waiting without a project"), markProjects()),
		"unknown":              sessionMark(t, markTime(markedAt), markHost("example-devpods"), markTitle("hidden"), markVisibilityUnknown),
		"missing":              sessionMark(t, markTime(markedAt), markHost("example-devpods"), markTitle("hidden")),
		"oversized":            refusedSessionMark(t, atBound, strings.Repeat("é", 128), strings.Repeat("é", 129)),
	})
	handler := sessionsHandler(d.clk(), d.registry, d.sessions, nil, nil, sessionListingOptions{marks: marks.read})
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
	if rows[2].State != "live" || rows[3].State != "suspended" {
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
	marks.set("asleep", sessionMark(t, markTime(markedAt), markProjects("OUT"), markEnded))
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
	listed := sessionMark(t, markTitle("waiting"), markProjects("OUT"))
	ended := sessionMark(t, markProjects("OUT"), markEnded)
	marks := fakeSessionMarks(t, map[string]string{"asleep": listed})
	available := true
	handler := sessionsHandler(d.clk(), d.registry, d.sessions, nil, nil, sessionListingOptions{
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
		if got := response.Header().Get("Envoy-Suspended-Listing"); got != want {
			t.Errorf("%s: Envoy-Suspended-Listing %q, want %q: %s", name, got, want, response.Body.String())
		}
	}
	get := func(path string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		return response
	}
	const path = "/v1/sessions?include=unresponsive,suspended"
	listing("a list that asks for no marks", get("/v1/sessions?include=unresponsive"), "")
	listing("every standing mark listed", get(path), "complete")
	marks.set("finished", ended)
	listing("an ended mark beside a listed one", get(path), "complete")
	for name, record := range map[string]string{
		"unknown visibility":          sessionMark(t, markVisibilityUnknown),
		"no visibility":               sessionMark(t),
		"no marked_at":                refusedSessionMark(t, listed, `"marked_at":"2026-12-22T08:09:10Z",`, ``),
		"an end naming an older mark": refusedSessionMark(t, ended, `"case":"a","n":3`, `"case":"a","n":2`),
		"an end naming a newer mark":  refusedSessionMark(t, ended, `"case":"a","n":3`, `"case":"a","n":4`),
		"an end with an empty snapshot": refusedSessionMark(t, ended,
			`"snapshot":{"stream_id":"CTXREC3b9K","seq":77}`, `"snapshot":{}`),
		"an unreadable mark": `{`,
	} {
		marks.set("left-out", record)
		listing(name, get(path), "partial")
	}
	marks.set("left-out", "")
	listing("the left-out mark removed", get(path), "complete")
	listing("a caller who may not see the mark", filteredQueryAtEdge(t, handler, path, "awake", "OTHER"), "partial")
	available = false
	listing("marks that cannot be read", get(path), "partial")
	off := sessionsHandler(d.clk(), d.registry, d.sessions, nil, nil, sessionListingOptions{})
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
	handler := sessionsHandler(d.clk(), d.registry, d.sessions, nil, nil, sessionListingOptions{dispatchPrincipal: testDispatchPrincipal})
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
		"session": sessionMark(t, markTime(stamp), markTitle("mark title"), markProjects()),
	})
	bucketAvailable := true
	handler := sessionsHandler(d.clk(), d.registry, d.sessions, nil, nil, sessionListingOptions{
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
		"session": sessionMark(t, markTitle("verified-title"), markHost("verified-host"), markProjects("OUT")),
	})
	handler := sessionsHandler(d.clk(), d.registry, d.sessions, nil, nil, sessionListingOptions{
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
		request: func(_ context.Context, subject string, data []byte) (*nats.Msg, error) {
			if id, ok := strings.CutPrefix(subject, markDirectGet); ok {
				body, found := f.records[id]
				return directMarkReply(body, found), nil
			}
			// The fixture's leader holds what its copies hold.
			return leaderMarkReply(subject, data, func(id string) (string, bool, bool) {
				body, found := f.records[id]
				return body, false, found
			})
		},
	}
	return store.list(ctx, ids)
}

// The cross-family gate's regression test at a1ba6a07: the leader's stored-key read and a
// replica's direct read can disagree on the same key. A direct answer that the mark is absent or
// ended lets the list leave the mark out and still say it is complete only where the stream
// leader gives that answer too.
func TestSol10RosterDoesNotSayCompleteWhenIndexAndReplicaDisagree(t *testing.T) {
	d, clock := stalledSessionsRig(t)
	register(t, d, "asleep", session.SessionEntry{MachineID: "test-machine", Title: "was running", Projects: []string{"OUT"}})
	clock.advance(3 * time.Hour)
	d.sessions.PruneLapsed()
	if _, presence := d.sessions.Lookup("asleep"); presence != session.Gone {
		t.Fatalf("control: presence is %s, want gone", presence)
	}
	register(t, d, "awake", session.SessionEntry{MachineID: "test-machine", Title: "running", Projects: []string{"OUT"}})
	standing := sessionMark(t, markProjects("OUT"))
	olderEnded := sessionMark(t, markProjects("OUT"), markEnded)
	// What the stream leader answers for mark.asleep: no read at all, a refusal (a NATS user
	// without the leader-read grant), a delete marker, a subject its index lists but it cannot
	// read, a subject its index no longer lists, or the record it holds.
	const (
		noLeaderRead = ""
		refused      = "refused"
		deleted      = "deleted"
		unreadable   = "unreadable"
		unlisted     = "unlisted"
	)
	for _, tc := range []struct {
		name, direct, leader, want string
		keyInLeaderIndex           bool
		wantIDs, wantLeaderReads   int
	}{
		{"standing confirmed", standing, noLeaderRead, "complete", true, 2, 0},
		{"lagging replica misses listed mark", "", refused, "partial", true, 1, 1},
		{"lagging replica returns older ended mark", olderEnded, refused, "partial", true, 1, 1},
		{"genuinely unlisted control", "", noLeaderRead, "complete", false, 1, 0},
		{"leader shows the mark a lagging replica misses", "", standing, "complete", true, 2, 1},
		{"leader shows the mark standing over a replica's older end", olderEnded, standing, "complete", true, 2, 1},
		{"leader confirms the replica's end", olderEnded, olderEnded, "complete", true, 1, 1},
		{"leader confirms the mark deleted", "", deleted, "complete", true, 1, 1},
		{"leader lists the mark but cannot read it", "", unreadable, "partial", true, 1, 1},
		{"leader no longer lists the mark", "", unlisted, "complete", true, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var indexReads, directReads, leaderReads int
			marks := sessionMarkStore{
				keys: func(_ context.Context, bucket, filter string) ([]string, error) {
					indexReads++
					if bucket != "envoy_session_marks" || filter != "mark.>" {
						return nil, errors.New("wrong index filter")
					}
					if !tc.keyInLeaderIndex {
						return nil, nil
					}
					return []string{"mark.asleep"}, nil
				},
				request: func(_ context.Context, subject string, data []byte) (*nats.Msg, error) {
					if strings.HasPrefix(subject, markDirectGet) {
						directReads++
						if subject != markDirectGet+"asleep" {
							return nil, errors.New("wrong direct subject")
						}
						return directMarkReply(tc.direct, tc.direct != ""), nil
					}
					if subject == markLeaderGet {
						leaderReads++
					}
					if tc.leader == refused {
						return nil, nats.ErrPermissionViolation
					}
					return leaderMarkReply(subject, data, func(id string) (string, bool, bool) {
						switch {
						case id != "asleep" || tc.leader == unlisted:
							return "", false, false
						case tc.leader == deleted:
							return "", true, true
						case tc.leader == unreadable:
							return "", false, true
						}
						return tc.leader, false, true
					})
				},
			}
			handler := sessionsHandler(d.clk(), d.registry, d.sessions, nil, nil, sessionListingOptions{marks: marks.list})
			r := httptest.NewRecorder()
			handler.ServeHTTP(r, httptest.NewRequest(http.MethodGet, "/v1/sessions?include=unresponsive,suspended", nil))
			if got := r.Header().Get("Envoy-Suspended-Listing"); got != tc.want {
				t.Errorf("Envoy-Suspended-Listing=%q, want %q with leader key=%t, %d direct and %d leader reads; body=%s",
					got, tc.want, tc.keyInLeaderIndex, directReads, leaderReads, r.Body)
			}
			var rows []listenerwire.SessionInfo
			if r.Code != http.StatusOK || json.Unmarshal(r.Body.Bytes(), &rows) != nil || len(rows) != tc.wantIDs || rows[len(rows)-1].SessionID != "awake" {
				t.Fatalf("HTTP %d, got rows %s want %d including awake", r.Code, r.Body, tc.wantIDs)
			}
			if tc.wantIDs == 2 && (rows[0].SessionID != "asleep" || rows[0].State != listenerwire.SessionSuspended || rows[0].MarkedAt != "2026-12-22T08:09:10Z") {
				t.Errorf("the leader's standing mark should show asleep suspended at its stored time: %+v", rows[0])
			}
			wantDirect := 0
			if tc.keyInLeaderIndex {
				wantDirect = 1
			}
			if indexReads != 1 || directReads != wantDirect || leaderReads != tc.wantLeaderReads {
				t.Errorf("index/direct/leader reads=%d/%d/%d, want 1/%d/%d", indexReads, directReads, leaderReads, wantDirect, tc.wantLeaderReads)
			}
		})
	}
}

// The listener takes a mark's title, host and project keys only within the native contract's
// bounds, and gives Dispatch exactly the verified project keys of a shown row's mark, which
// Dispatch's roster check of each row's projects reads. A mark past a bound is withheld, so the
// list says it is partial; it is never shown with fewer keys or a cut field.
func TestASuspendedRowKeepsTheContractsBoundsAndItsVerifiedProjects(t *testing.T) {
	t.Parallel()
	if native.MarkProjectsMax != 64 || native.MarkTitleMaxBytes != 256 || native.MarkHostMaxBytes != 64 {
		t.Fatalf("the contract's bounds are %d projects, a %d-byte title and a %d-byte host; the listener's own were 64, 256 and 64",
			native.MarkProjectsMax, native.MarkTitleMaxBytes, native.MarkHostMaxBytes)
	}
	d, _ := stalledSessionsRig(t)
	projects := make([]string, native.MarkProjectsMax)
	for i := range projects {
		projects[i] = fmt.Sprintf("P%02d", i)
	}
	title, host := strings.Repeat("é", native.MarkTitleMaxBytes/2), strings.Repeat("h", native.MarkHostMaxBytes)
	atBounds := sessionMark(t, markTitle(title), markHost(host), markProjects(projects...))
	last := fmt.Sprintf("%q]", projects[len(projects)-1])
	marks := fakeSessionMarks(t, map[string]string{
		"at-bounds":     atBounds,
		"projects-past": refusedSessionMark(t, atBounds, last, fmt.Sprintf("%q,%q]", projects[len(projects)-1], "Q00")),
		"title-past":    refusedSessionMark(t, atBounds, title, title+"é"),
		"host-past":     refusedSessionMark(t, atBounds, `"host":"`+host+`"`, `"host":"`+host+`h"`),
	})
	handler := sessionsHandler(d.clk(), d.registry, d.sessions, nil, nil, sessionListingOptions{
		dispatchPrincipal: testDispatchPrincipal, marks: marks.read,
	})
	list := func(want string) []listenerwire.SessionInfo {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, "/v1/sessions?include=unresponsive,suspended", nil)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request.WithContext(withVerifiedPrincipal(request.Context(), testDispatchPrincipal)))
		var rows []listenerwire.SessionInfo
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &rows) != nil {
			t.Fatalf("roster: %d %s", response.Code, response.Body.String())
		}
		if got := response.Header().Get("Envoy-Suspended-Listing"); got != want {
			t.Errorf("Envoy-Suspended-Listing=%q, want %q: %s", got, want, response.Body.String())
		}
		return rows
	}
	rows := list("partial")
	if len(rows) != 1 || rows[0].SessionID != "at-bounds" || rows[0].Title != title || rows[0].Host != host ||
		rows[0].Projects == nil || !slices.Equal(*rows[0].Projects, projects) {
		t.Fatalf("want only at-bounds, whole, with its %d project keys: %+v", len(projects), rows)
	}
	for _, id := range []string{"projects-past", "title-past", "host-past"} {
		marks.set(id, "")
	}
	if rows := list("complete"); len(rows) != 1 || rows[0].SessionID != "at-bounds" {
		t.Fatalf("want at-bounds alone: %+v", rows)
	}
}
