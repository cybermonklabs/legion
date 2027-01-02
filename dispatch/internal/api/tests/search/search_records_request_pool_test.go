//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

// TestSearchRecordsAnswerTheSameInEachStateOfRowSecurity: alice and dave (full members), rita and tess (limited to SEEN
// once the test limits somebody), their agents and other callers make searches, and alice and dave open a hit of their
// own. Each person reads the search records beside a request pool in each state of row security, once with every project
// public and once with HIDDEN private to alice: the whole list, then page by page, by offset and after the last record of
// each page. Each read answers as the same route on the tables' owner's pool, which only the server's own rule holds, and
// each page holds the records of the whole list at its place, with the whole list's total, so no page comes out short.
// While every project is public, both full members read alice's search in a project that does not exist and the search
// of an agent recorded after it; with HIDDEN private, neither reads the first, and of the second only alice, who sees
// every project. At the end, alice's newest record, the opened hits and the issues of SEEN are hidden from the
// role of requests. The route then shows none of them, and a read after that record is refused as one after the newest: it
// reads each in that role.
func TestSearchRecordsAnswerTheSameInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	for _, hiddenPrivate := range []bool{false, true} {
		world := "every project public"
		if hiddenPrivate {
			world = "HIDDEN private"
		}
		t.Run(world, func(t *testing.T) {
			t.Parallel()
			searchRecordsInEachStateOfRowSecurity(t, hiddenPrivate)
		})
	}
}

func searchRecordsInEachStateOfRowSecurity(t *testing.T, hiddenPrivate bool) {
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	owner := served.Deps
	owner.Requests = owner.Store
	byRule := testserver.RoutesUnderViewer(t, served, testserver.DirectServer(owner), "GET /api/v2/search-records")
	ctx := context.Background()
	const dave, rita, tess = "dave@example.com", "rita@example.com", "tess@example.com"
	const alicesAgent, davesAgent, ritasAgent, roaming = "alices-agent", "daves-agent", "ritas-agent", "roaming-agent"
	const recordedLate, neverRecorded, service = "recorded-late-agent", "never-recorded-agent", "ci/lantern-indexer"
	seen := apitest.CreateInteractionIssue(t, handler, "SEEN", "Lanternwick roster", "Notes on the roster.").Key
	hidden := apitest.CreateInteractionIssue(t, handler, "HIDDEN", "Hidden roster", "Notes on the hidden roster.").Key
	for _, person := range []string{"alice", dave} {
		testserver.SeedMember(t, database, deps, person, "full", "")
	}
	for _, use := range []store.SessionUse{
		{Session: alicesAgent, Person: "alice", Project: "SEEN", Projects: []string{"SEEN"}, Broker: true},
		{Session: davesAgent, Person: dave, Project: "SEEN", Projects: []string{"SEEN"}, Broker: true},
		{Session: ritasAgent, Person: rita, Project: "SEEN", Projects: []string{"SEEN"}, Broker: true},
		{Session: roaming},
	} {
		if _, err := store.RecordSessionUse(ctx, database.Pool, use); err != nil {
			t.Fatalf("record the use of %s: %v", use.Session, err)
		}
	}
	apitest.SeedExec(t, database, "the key fill of search records has begun", `insert into key_fills (table_name, started_at) values ('search_records', now())
		on conflict (table_name) do update set started_at = excluded.started_at`)
	apitest.SeedExec(t, database, "the sessions' projects are filled", `insert into session_projects_filled default values on conflict do nothing`)

	const inSeen, inHidden = `{"projects":["SEEN"],"project_count":1}`, `{"projects":["HIDDEN"],"project_count":1}`
	const inNope, lateAgents = "alice's search in NOPE, which no project has", "the search in SEEN of an agent recorded after it"
	type search struct{ name, kind, caller, filters, acting string }
	searches := []search{
		{"alice's search", "user", "alice", `{}`, ""},
		{"alice's search in SEEN", "user", "alice", inSeen, ""},
		{"alice's search in HIDDEN", "user", "alice", inHidden, ""},
		{"alice's number in SEEN", "user", "alice", `{"number_project":"SEEN"}`, ""},
		{inNope, "user", "alice", `{"projects":["NOPE"],"project_count":1}`, ""},
		{"the search that alice's agent made for her", "user", "alice", `{}`, alicesAgent},
		{"alice's token's search", "token", "alice", `{}`, ""},
		{"alice's agent's search in SEEN", "session", alicesAgent, inSeen, ""},
		{"dave's search", "user", dave, `{}`, ""},
		{"dave's search in SEEN", "user", dave, inSeen, ""},
		{"dave's agent's search in SEEN", "session", davesAgent, inSeen, ""},
		{"rita's search", "user", rita, `{}`, ""},
		{"rita's search in SEEN", "user", rita, inSeen, ""},
		{"rita's number in SEEN", "user", rita, `{"number_project":"SEEN"}`, ""},
		{"rita's agent's search in SEEN", "session", ritasAgent, inSeen, ""},
		{"the search that rita's agent made for her with its broker token", "broker-token", rita, `{}`, ritasAgent},
		{"the roaming agent's search in SEEN", "session", roaming, inSeen, ""},
		{lateAgents, "session", recordedLate, inSeen, ""},
		{"the search in SEEN of an agent never recorded", "session", neverRecorded, inSeen, ""},
		{"the service-account token's search in SEEN", "service", service, inSeen, ""},
		{"the shared token's search", "shared-token", "", `{}`, ""},
		{"an anonymous search", "anonymous", "", `{}`, ""},
	}
	seeded := make([]apitest.SeededSearchRecord, len(searches))
	for index, made := range searches {
		seeded[index] = apitest.SeededSearchRecord{CallerKind: made.kind, CallerID: made.caller, Filters: made.filters, ActingSession: made.acting,
			Kinds: []string{"issue", "issue"}, Ids: []string{seen, hidden}}
	}
	ids := apitest.SeedSearchRecords(t, database, seeded...)
	idOf := map[string]string{}
	for index, made := range searches {
		idOf[made.name] = ids[index]
	}
	for _, session := range []string{roaming, davesAgent} {
		apitest.SeedExec(t, database, session+" works in HIDDEN", `insert into session_projects (session_id, project_key) values ($1, 'HIDDEN') on conflict do nothing`, session)
	}
	if _, err := store.RecordSessionUse(ctx, database.Pool, store.SessionUse{Session: recordedLate, Person: dave, Project: "SEEN", Projects: []string{"SEEN"}, Broker: true}); err != nil {
		t.Fatalf("record the use of %s after its search: %v", recordedLate, err)
	}
	for opener, made := range map[string]string{"alice": "alice's search in SEEN", dave: "dave's search in SEEN"} {
		if answer := openHit(t, handler, idOf[made], opener, uuid.NewString(), map[string]any{"kind": "issue", "id": seen, "rank": 1}); answer.Code != http.StatusCreated {
			t.Fatalf("%s opens a hit of %s: %d %s, want 201", opener, made, answer.Code, answer.Body)
		}
	}
	if hiddenPrivate {
		testserver.MakeProjectPrivate(t, database, deps, "HIDDEN")
	}

	now := time.Now().UTC()
	target := func(query url.Values) string {
		query.Set("from", now.Add(-time.Hour).Format(time.RFC3339Nano))
		query.Set("to", now.Add(time.Hour).Format(time.RFC3339Nano))
		return "/api/v2/search-records?" + query.Encode()
	}
	read := func(on http.Handler, login string, query url.Values) (string, searchRecordsAnswer) {
		t.Helper()
		path := target(query)
		response := apitest.DispatchRequest(t, on, http.MethodGet, path, nil, login)
		body := response.Body.String()
		var answer searchRecordsAnswer
		if response.Code != http.StatusOK || json.Unmarshal([]byte(body), &answer) != nil || answer.Total == nil {
			t.Fatalf("GET %s as %s: %d %s, want 200 and a total", path, login, response.Code, body)
		}
		return body, answer
	}
	same := func(who, login string, query url.Values) searchRecordsAnswer {
		t.Helper()
		body, answer := read(handler, login, query)
		if want, _ := read(byRule, login, query); body != want {
			t.Errorf("%s, %s beside the request pool answers\n%s\nwant what the route answers on the tables' owner's pool\n%s", who, query.Encode(), body, want)
		}
		return answer
	}
	const page = 4
	requirePage := func(who string, answer searchRecordsAnswer, whole []string, at int) {
		t.Helper()
		want := whole[min(at, len(whole)):min(at+page, len(whole))]
		if got := searchRecordIDs(answer); !slices.Equal(got, want) || *answer.Total != len(whole) {
			t.Errorf("%s, the page at %d holds %v and total %d, want %v of the whole list and its total %d", who, at, got, *answer.Total, want, len(whole))
		}
	}
	readAll := func(who, login string) []string {
		t.Helper()
		answer := same(who, login, url.Values{"limit": {"500"}})
		whole := searchRecordIDs(answer)
		if *answer.Total != len(whole) {
			t.Errorf("%s, the whole list holds %d records and total %d", who, len(whole), *answer.Total)
		}
		for at := 0; at == 0 || at < len(whole); at += page {
			requirePage(who+", by offset", same(who+", by offset", login, url.Values{"limit": {strconv.Itoa(page)}, "offset": {strconv.Itoa(at)}}), whole, at)
		}
		query := url.Values{"limit": {strconv.Itoa(page)}}
		for at := 0; at <= len(whole); at += page {
			answer := same(who+", after a position", login, query)
			requirePage(who+", after a position", answer, whole, at)
			if len(answer.Items) < page {
				break
			}
			query.Set("after", searchRecordPosition(answer.Items[len(answer.Items)-1]))
		}
		return whole
	}
	limit := func() {
		for _, person := range []string{rita, tess} {
			testserver.SeedMember(t, database, deps, person, "restricted", "SEEN")
		}
	}
	testserver.InEachRowSecurityState(t, database, &roles, limit, func(state testserver.RowSecurityState) {
		state.RequireRole(t, "the search records", func() {
			for _, full := range []string{"alice", dave} {
				who := "while " + state.Name + ", " + full
				whole := readAll(who, full)
				if got, want := slices.Contains(whole, idOf[inNope]), !hiddenPrivate; got != want {
					t.Errorf("%s lists %q: %t, want %t", who, inNope, got, want)
				}
				if got, want := slices.Contains(whole, idOf[lateAgents]), !hiddenPrivate || full == "alice"; got != want {
					t.Errorf("%s lists %q: %t, want %t", who, lateAgents, got, want)
				}
			}
			if !state.Policies {
				return
			}
			readAll("while "+state.Name+", tess", tess)
			if whole := readAll("while "+state.Name+", rita", rita); !slices.Contains(whole, idOf["rita's search in SEEN"]) || slices.Contains(whole, idOf["alice's search in SEEN"]) {
				t.Errorf("while %s, rita lists %v, want her search in SEEN and not alice's", state.Name, whole)
			}
		})
	})

	_, before := read(byRule, "alice", url.Values{"limit": {"500"}})
	newest := before.Items[len(before.Items)-1]
	storetest.HideFromRequests(t, database, "search_records", `id = '`+newest.ID+`'::uuid`)
	storetest.HideFromRequests(t, database, "search_opened_hits", `true`)
	storetest.HideFromRequests(t, database, "issues", `project_key = 'SEEN'`)
	_, got := read(handler, "alice", url.Values{"limit": {"500"}})
	_, want := read(byRule, "alice", url.Values{"limit": {"500"}})
	if listed := searchRecordIDs(want); !slices.Equal(searchRecordIDs(got), slices.DeleteFunc(listed, func(id string) bool { return id == newest.ID })) ||
		*got.Total != *want.Total-1 || !slices.Contains(searchRecordIDs(want), newest.ID) {
		t.Errorf("with alice's newest record hidden from the role of requests, she lists %v and total %d, want %v without %s and total %d",
			searchRecordIDs(got), *got.Total, searchRecordIDs(want), newest.ID, *want.Total-1)
	}
	afterNewest := url.Values{"limit": {"500"}, "after": {searchRecordPosition(newest)}}
	read(byRule, "alice", afterNewest)
	requireOpenedHitRefused(t, "alice's read after her newest record, which the role of requests does not see",
		apitest.DispatchRequest(t, handler, http.MethodGet, target(afterNewest), nil, "alice"), apicode.PositionInvalid)
	names := func(answer searchRecordsAnswer, item string) (opened, named int) {
		quoted, _ := json.Marshal(item)
		for _, record := range answer.Items {
			opened += len(record.OpenedHits)
			for _, result := range record.Results {
				if string(result["id"]) == string(quoted) {
					named++
				}
			}
		}
		return opened, named
	}
	if opened, named := names(got, seen); opened != 0 || named != 0 {
		t.Errorf("with the opened hits and the issues of SEEN hidden from the role of requests, alice reads %d opened hits and %d results that name %s, want none", opened, named, seen)
	}
	if opened, named := names(want, seen); opened == 0 || named == 0 {
		t.Errorf("control: on the tables' owner's pool alice reads %d opened hits and %d results that name %s, want some of each", opened, named, seen)
	}
}
