package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside/comparison"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg"
	"github.com/sjawhar/envoy/internal/testwait"
)

type stub struct {
	*sideServers
	mux         *http.ServeMux
	mu          sync.Mutex
	told, lines []string
	settling    func(context.Context)
}

func newStub(t *testing.T, schema string) *stub {
	t.Helper()
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, testpg.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, pool.Close)
	if _, err := pool.Exec(ctx, schema); err != nil {
		t.Fatalf("make the schema: %v", err)
	}
	if err := sidebyside.AlignIDs(ctx, pool); err != nil {
		t.Fatal(err)
	}
	pool.Reset()
	if _, err := sidebyside.InstallChangeLog(ctx, pool); err != nil {
		t.Fatal(err)
	}
	s := &stub{sideServers: newSide(comparison.Base), mux: http.NewServeMux()}
	server := httptest.NewServer(s.mux)
	testcleanup.Add(t, server.Close)
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/line" {
			line, err := strconv.Atoi(string(body))
			if err == nil {
				err = sidebyside.StartLine(r.Context(), pool, line)
			}
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			s.mu.Lock()
			s.lines = append(s.lines, string(body))
			s.mu.Unlock()
		} else if r.Method == http.MethodPost {
			if s.settling != nil && r.URL.Path == "/settle" {
				s.settling(r.Context())
			}
			s.mu.Lock()
			s.told = append(s.told, strings.TrimSpace(r.URL.Path+" "+string(body)))
			s.mu.Unlock()
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	testcleanup.Add(t, control.Close)
	s.pool, s.servers, s.control = pool, map[string]string{"": server.URL}, control.URL
	return s
}

func (s *stub) exec(t *testing.T, statement string, args ...any) {
	t.Helper()
	if _, err := s.pool.Exec(t.Context(), statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func (s *stub) answers(w http.ResponseWriter, r *http.Request, status int, statement string, args ...any) {
	var body []byte
	err := s.pool.QueryRow(r.Context(), statement, args...).Scan(&body)
	if errors.Is(err, pgx.ErrNoRows) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func sendTo(t *testing.T, left, right *stub, requests ...sidebyside.Request) *runLog {
	t.Helper()
	return sendOn(t, [2]*sideServers{left.sideServers, right.sideServers}, requests)
}

func noneFound(t *testing.T, log *runLog) {
	t.Helper()
	if len(log.Differences)+len(log.ServedOtherwise)+len(log.Unheld) != 0 {
		t.Errorf("differences %+v, served otherwise %+v, unheld %+v; want none", log.Differences, log.ServedOtherwise, log.Unheld)
	}
}

func TestARequestIsSentToBothSidesAtOnce(t *testing.T) {
	t.Parallel()
	left, right := newStub(t, ""), newStub(t, "")
	var arrived sync.WaitGroup
	arrived.Add(2)
	met := make(chan struct{})
	go func() {
		arrived.Wait()
		close(met)
	}()
	for _, s := range []*stub{left, right} {
		s.mux.HandleFunc("GET /meet", func(w http.ResponseWriter, _ *http.Request) {
			arrived.Done()
			select {
			case <-met:
				w.WriteHeader(http.StatusNoContent)
			case <-testwait.Context(t).Done():
				w.WriteHeader(http.StatusGatewayTimeout)
			}
		})
	}
	noneFound(t, sendTo(t, left, right, sidebyside.Request{Mount: "GET /meet", Method: http.MethodGet, Target: "/meet",
		Answer: &sidebyside.Answer{Status: http.StatusNoContent}}))
}

const checksSchema = `
create table checks (id uuid primary key default gen_random_uuid(), issue_key text not null, made timestamptz not null default now());
create table events (id bigserial primary key, issue_key text, artifact_id uuid, project_key text, seq int not null, type text not null);`

func checksServer(t *testing.T, first int) *stub {
	t.Helper()
	s := newStub(t, checksSchema)
	s.exec(t, `select setval('events_id_seq', $1, false)`, first)
	s.mux.HandleFunc("POST /issues/{key}", func(w http.ResponseWriter, r *http.Request) {
		s.answers(w, r, http.StatusCreated, `with filed as (insert into checks (issue_key) values ($1)),
			told as (insert into events (issue_key, seq, type) values ($1, 1, 'ask.answered')) select '{}'::bytea`, r.PathValue("key"))
	})
	s.mux.HandleFunc("GET /checks/{id}", func(w http.ResponseWriter, r *http.Request) {
		s.answers(w, r, http.StatusOK, `select convert_to(jsonb_build_object('issue_key', issue_key)::text, 'utf8') from checks where id::text = $1`, r.PathValue("id"))
	})
	s.mux.HandleFunc("PUT /agreement", func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Event int64 `json:"answer_event_id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&input)
		s.answers(w, r, http.StatusOK, `select convert_to(jsonb_build_object('issue_key', issue_key)::text, 'utf8') from events where id = $1`, input.Event)
	})
	return s
}

const recordedCheck = "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"

func files(issue string) sidebyside.Request {
	return sidebyside.Request{Mount: "POST /issues/{key}", Method: http.MethodPost, Target: "/issues/" + issue, Writes: true}
}

// A drive read a check's id, and an event's number, from the recorder's store, and no answer showed
// either: each side is sent the id of the row it wrote in that row's place.
func TestARequestThatNamesARowOnlyTheStoreShowedReachesEachSidesOwn(t *testing.T) {
	t.Parallel()
	read := sidebyside.Request{Mount: "GET /checks/{id}", Method: http.MethodGet, Target: "/checks/" + recordedCheck, Answer: &sidebyside.Answer{Status: http.StatusOK},
		Names: []sidebyside.Name{{Value: recordedCheck, Table: "checks", Row: json.RawMessage(`{"id":"` + recordedCheck + `","issue_key":"A-2","made":"2026-12-27T10:00:00Z"}`)}}}
	again := read
	again.Names = nil
	agree := sidebyside.Request{Mount: "PUT /agreement", Method: http.MethodPut, Target: "/agreement", Body: []byte(`{"agreed":true,"answer_event_id":41}`), Writes: true,
		Answer: &sidebyside.Answer{Status: http.StatusOK},
		Names:  []sidebyside.Name{{Value: "41", Table: "events", Row: json.RawMessage(`{"id":41,"issue_key":"A-2","seq":1,"type":"ask.answered"}`)}}}
	noneFound(t, sendTo(t, checksServer(t, 7), checksServer(t, 90), files("A-1"), files("A-2"), files("A-3"), read, again, agree))
}

// The record names the recorder's id alone. Each side is sent every form of the id it gave its own row, and
// two refusals that repeat what they were sent are no difference.
func TestEachSideIsSentTheFormsOfItsOwnID(t *testing.T) {
	t.Parallel()
	requests := []sidebyside.Request{files("A-1")}
	for _, form := range sidebyside.PathForms(sidebyside.PathID) {
		requests = append(requests, sidebyside.Request{Mount: "GET /refused/{id}", Kind: sidebyside.KindPathForm, Method: http.MethodGet, Target: "/refused/" + recordedCheck + "?whole=true",
			Form: &sidebyside.PathForm{Segment: 2, Form: form}, Answer: &sidebyside.Answer{Status: http.StatusNotFound},
			Names: []sidebyside.Name{{Value: recordedCheck, Table: "checks", Row: json.RawMessage(`{"id":"` + recordedCheck + `","issue_key":"A-1"}`)}}})
	}
	sides, asked := [2]*stub{checksServer(t, 1), checksServer(t, 1)}, [2][]string{}
	for which, s := range sides {
		s.mux.HandleFunc("GET /refused/{id}", func(w http.ResponseWriter, r *http.Request) {
			asked[which] = append(asked[which], r.PathValue("id")+"?"+r.URL.RawQuery)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "no check has the id " + r.PathValue("id")})
		})
	}
	noneFound(t, sendTo(t, sides[comparison.Base], sides[comparison.Head], requests...))
	for which, s := range sides {
		var own string
		if err := s.pool.QueryRow(t.Context(), `select id::text from checks`).Scan(&own); err != nil {
			t.Fatal(err)
		}
		want := []string{strings.ToUpper(own), own[:8] + own[9:13] + own[14:18] + own[19:23] + own[24:], "{" + own + "}", "urn:uuid:" + own, own[:35], own + "0",
			own + " ", own[:18] + "/" + own[18:], own[:18] + "\x00" + own[18:], own[:18] + "\xff" + own[18:], own + strings.Repeat("x", 69_964)}
		for k := range want {
			want[k] += "?whole=true"
			if len(asked[which]) != len(want) || asked[which][k] != want[k] {
				t.Errorf("the %s, whose row has the id %s, was asked for %.300q, want %.300q", comparison.Side(which), own, asked[which], want)
				break
			}
		}
	}
}

func TestARequestRewrittenTwiceHoldsItsPathFormOnce(t *testing.T) {
	t.Parallel()
	const own = "9d7e3b14-21c3-4a6f-8e2d-77c1b0a4f902"
	s := &sideServers{ids: map[string]string{recordedCheck: own}}
	once := s.rewrite(sidebyside.Request{Target: "/checks/" + recordedCheck, Form: &sidebyside.PathForm{Segment: 2, Form: "one character longer"}})
	if twice := s.rewrite(once); once.Target != "/checks/"+own+"0" || twice.Target != once.Target {
		t.Errorf("the request goes to %s, and rewritten again to %s; want the side's own id and one character, both times", once.Target, twice.Target)
	}
}

// Of rows equally like the recorded one, a side's own is the one in its place, and only where the side holds
// as many of them as the recorder did.
func TestARowIsFoundByItsPlaceAmongTheRowsAlike(t *testing.T) {
	t.Parallel()
	row := func(id, issue, made string) map[string]any {
		return map[string]any{"id": id, "issue_key": issue, "made": made}
	}
	recorded := row("recorded", "A-2", "10:00")
	written := []map[string]any{row("one", "A-1", "11:00"), row("two", "A-2", "11:01"), row("three", "A-2", "11:02")}
	for _, c := range []struct {
		place, alike int
		written      []map[string]any
		want         string
	}{
		{place: 0, alike: 2, written: written, want: "two"},
		{place: 1, alike: 2, written: written, want: "three"},
		{place: 1, alike: 3, written: written},
		{place: 0, alike: 1, written: written},
		{place: 0, alike: 1, written: written[:1]},
		{place: 0, alike: 1},
	} {
		own, found := inPlaceOf(sidebyside.Name{Table: "checks", Place: c.place, Alike: c.alike}, recorded, c.written)
		if own != c.want || found != (c.want != "") {
			t.Errorf("place %d of %d alike among %d rows finds %q (%t), want %q", c.place, c.alike, len(c.written), own, found, c.want)
		}
	}
}

// A row a request or a replay names that a side holds none of, or two it cannot tell apart, is a
// failure of the run: that side was not in the state the line needs.
func TestARowASideDoesNotHoldIsAFailureOfTheRun(t *testing.T) {
	t.Parallel()
	row := json.RawMessage(`{"id":"` + recordedCheck + `","issue_key":"A-2"}`)
	read := sidebyside.Request{Mount: "GET /checks/{id}", Method: http.MethodGet, Target: "/checks/" + recordedCheck,
		Names: []sidebyside.Name{{Value: recordedCheck, Table: "checks", Row: row}}}
	changed := sidebyside.Request{Mount: "GET /checks/{id}", Replay: []sidebyside.Change{
		{Table: "checks", Op: "UPDATE", Old: row, New: json.RawMessage(`{"id":"` + recordedCheck + `","issue_key":"A-9"}`), Depth: 1}}}
	log := sendTo(t, checksServer(t, 1), checksServer(t, 1), files("A-1"), files("A-1"), read, changed)
	var named []string
	for _, row := range log.Unheld {
		named = append(named, fmt.Sprintf("%d %s %s", row.Request, row.Side, strings.Fields(row.Row)[0]))
	}
	if want := []string{"2 base checks", "2 head checks", "3 base checks", "3 head checks"}; !slices.Equal(named, want) {
		t.Fatalf("unheld rows: %q (%+v), want %q", named, log.Unheld, want)
	}
	summary := newReport(nil, nil, log, scope{}).markdown()
	if !strings.Contains(summary, "4 rows a request or a replay names are not on a side") {
		t.Errorf("the summary does not count the rows no side holds:\n%s", summary)
	}
}

// The rows of a table with no primary key are named by what they hold: a time that each side gave its own row
// is passed over, and it chooses between two rows that are alike without it.
func TestARowOfATableWithoutAPrimaryKeyIsReplayedByWhatItHolds(t *testing.T) {
	t.Parallel()
	placesServer := func() *stub {
		s := newStub(t, `create table places (session text not null, project text, day date, first_at timestamptz not null default now());`)
		s.mux.HandleFunc("POST /places/{session}/{project}", func(w http.ResponseWriter, r *http.Request) {
			s.answers(w, r, http.StatusCreated, `with placed as (insert into places (session, project) values ($1, $2)) select '{}'::bytea`,
				r.PathValue("session"), r.PathValue("project"))
		})
		return s
	}
	place := func(project, at string) json.RawMessage {
		return json.RawMessage(`{"session":"s","project":` + project + `,"first_at":"2026-12-27T1` + at + `:00:00Z"}`)
	}
	request := func(project string) sidebyside.Request {
		return sidebyside.Request{Mount: "POST /places/{session}/{project}", Method: http.MethodPost, Target: "/places/s/" + project, Writes: true}
	}
	replayed := func(changes ...sidebyside.Change) sidebyside.Request {
		for index := range changes {
			changes[index].Table, changes[index].Depth = "places", 1
		}
		return sidebyside.Request{Mount: "GET /places", Replay: changes}
	}
	base, head := placesServer(), placesServer()
	noneFound(t, sendTo(t, base, head, request("A"), request("B"), request("B"), request("C"), replayed(
		sidebyside.Change{Op: "DELETE", Old: place(`"B"`, "0")},
		sidebyside.Change{Op: "UPDATE", Old: place(`"C"`, "0"), New: place("null", "0")},
		sidebyside.Change{Op: "INSERT", New: place(`"D"`, "1")},
		sidebyside.Change{Op: "INSERT", New: place(`"D"`, "2")},
		sidebyside.Change{Op: "DELETE", Old: place(`"D"`, "2")},
	)))
	for which, s := range []*stub{base, head} {
		var held string
		if err := s.pool.QueryRow(t.Context(), `select string_agg(coalesce(project, 'none') || case project when 'D' then extract(hour from first_at at time zone 'UTC')::text else '' end,
			' ' order by project) from places`).Scan(&held); err != nil {
			t.Fatal(err)
		}
		if want := "A B D11 none"; held != want {
			t.Errorf("the %s holds the places %q, want %q", comparison.Side(which), held, want)
		}
	}
	onDay := func(day string) json.RawMessage {
		return json.RawMessage(`{"session":"s","project":"E","day":"2026-12-` + day + `","first_at":"2026-12-27T10:00:00Z"}`)
	}
	gone := sendTo(t, placesServer(), placesServer(), request("A"), replayed(
		sidebyside.Change{Op: "DELETE", Old: place(`"B"`, "0")},
		sidebyside.Change{Op: "INSERT", New: onDay("27")},
		sidebyside.Change{Op: "DELETE", Old: onDay("28")},
	))
	if len(gone.Unheld) != 4 {
		t.Errorf("two rows that no side holds, one of them held but for its day, are named %d times, want each once for each side: %+v", len(gone.Unheld), gone.Unheld)
	}
}

// A drive's Setup closed a document's room and gave the fake secrets broker an answer: each side is
// told both, the document by that side's own id, before the requests after them, and settles.
func TestAStateASetupSetOutsideTheDatabaseIsSetOnEachSide(t *testing.T) {
	t.Parallel()
	sides := [2]*stub{newStub(t, checksSchema), newStub(t, checksSchema)}
	for _, s := range sides {
		s.mux.HandleFunc("POST /documents", func(w http.ResponseWriter, r *http.Request) {
			s.answers(w, r, http.StatusCreated, `insert into checks (issue_key) values ('A-1') returning convert_to(jsonb_build_object('id', id)::text, 'utf8')`)
		})
	}
	log := sendTo(t, sides[comparison.Base], sides[comparison.Head],
		sidebyside.Request{Mount: "POST /rebuild", Setup: 1, Method: http.MethodPost, Target: "/documents", Writes: true,
			Answer: &sidebyside.Answer{Status: http.StatusCreated, Body: []byte(`{"id":"` + recordedCheck + `"}`)}},
		sidebyside.Request{Mount: "POST /rebuild", Setup: 1, State: &sidebyside.State{Evicted: recordedCheck}},
		sidebyside.Request{Mount: "POST /rebuild", Setup: 1, State: &sidebyside.State{Secret: &sidebyside.SecretAnswer{Method: "GET", Path: "/v1/pending", Status: 200, Body: "{}"}}})
	noneFound(t, log)
	for which, s := range sides {
		var own string
		if err := s.pool.QueryRow(t.Context(), `select id::text from checks`).Scan(&own); err != nil {
			t.Fatal(err)
		}
		want := []string{"/settle", `/state {"evicted":"` + own + `"}`, "/settle", `/state {"secret":{"method":"GET","path":"/v1/pending","status":200,"body":"{}"}}`, "/settle", "/settle"}
		if !slices.Equal(s.told, want) {
			t.Errorf("the %s was told %q, want %q", comparison.Side(which), s.told, want)
		}
	}
	if replayed := newReport(nil, nil, log, scope{}); replayed.Requests != 1 {
		t.Errorf("the report counts %d requests, want the one: a state is none", replayed.Requests)
	}
}

func marksServer(t *testing.T, order, pinned string) *stub {
	t.Helper()
	s := newStub(t, `create table marks (kind text not null, id uuid primary key default gen_random_uuid(), name text not null, pinned boolean not null default false);`)
	s.mux.HandleFunc("POST /marks/{name}", func(w http.ResponseWriter, r *http.Request) {
		s.answers(w, r, http.StatusCreated, `insert into marks (kind, name, pinned) values ('thread', $1, $1 = $2)
			returning convert_to(jsonb_build_object('id', id)::text, 'utf8')`, r.PathValue("name"), pinned)
	})
	s.mux.HandleFunc("GET /marks/{id}", func(w http.ResponseWriter, r *http.Request) {
		s.answers(w, r, http.StatusOK, `select convert_to(jsonb_build_object('name', name)::text, 'utf8') from marks where id::text = $1`, r.PathValue("id"))
	})
	s.mux.HandleFunc("GET /api/v2/me/marks", func(w http.ResponseWriter, r *http.Request) {
		limit, offset := 2, 0
		if asked := r.URL.Query().Get("limit"); asked != "" {
			limit, _ = strconv.Atoi(asked)
		}
		offset, _ = strconv.Atoi(r.URL.Query().Get("offset"))
		s.answers(w, r, http.StatusOK, `select convert_to(jsonb_build_object('total', (select count(*) from marks), 'limit', $1::int, 'offset', $2::int, 'items',
			coalesce((select jsonb_agg(to_jsonb(m) - 'at' order by at) from (select kind, id, name, pinned, row_number() over (order by kind, id `+order+`) as at from marks
				order by kind, id `+order+` limit $1 offset $2) m), '[]'))::text, 'utf8')`, limit, offset)
	})
	return s
}

// The caller's marks are listed by kind and then by random ids, so each side's page of them holds
// other rows, in another order. The run reads the whole list on both sides, pairs its rows by the
// map of the ids, and compares each, and holds each side to its own order.
func TestAListOrderedByRandomIDsIsComparedWholeRowByRow(t *testing.T) {
	t.Parallel()
	var requests []sidebyside.Request
	for k := range 5 {
		requests = append(requests, sidebyside.Request{Mount: "POST /marks", Method: http.MethodPost, Target: fmt.Sprintf("/marks/m%d", k), Writes: true})
	}
	const first, second = "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d", "1a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
	list := sidebyside.Request{Mount: "GET /api/v2/me/marks", Method: http.MethodGet, Target: "/api/v2/me/marks",
		Answer: &sidebyside.Answer{Status: http.StatusOK, Body: []byte(`{"items":[{"id":"` + first + `"},{"id":"` + second + `"}],"total":5}`)}}
	named := sidebyside.Request{Mount: "GET /marks/{id}", Method: http.MethodGet, Target: "/marks/" + second, Answer: &sidebyside.Answer{Status: http.StatusOK},
		Names: []sidebyside.Name{{Value: second, Table: "marks", Row: json.RawMessage(`{"id":"` + second + `","kind":"thread","name":"m3","pinned":false}`)}}}
	requests = append(requests, list, named)
	noneFound(t, sendTo(t, marksServer(t, "", ""), marksServer(t, "", ""), requests...))

	pinned := sendTo(t, marksServer(t, "", ""), marksServer(t, "", "m4"), append(slices.Clone(requests[:5]), list)...)
	var where []string
	for _, found := range pinned.Differences {
		if found.Request == 5 {
			where = append(where, placeOf(found.Where)+" "+found.Base+" "+found.Head)
		}
	}
	if want := []string{"body /items/*/pinned false true"}; !slices.Equal(where, want) {
		t.Errorf("a mark pinned on the head alone: the list differs at %q, want %q", where, want)
	}
	turned := sendTo(t, marksServer(t, "", ""), marksServer(t, "desc", ""), append(slices.Clone(requests[:5]), list)...)
	if len(turned.Differences) != 1 || turned.Differences[0].Where != "body /items (their order by id)" {
		t.Errorf("a head that lists them the other way round: %+v, want their order alone", turned.Differences)
	}
}

// Search takes the best hundred items of a kind from an index that breaks a tie by where the row lies
// in the table, which each side's own writes and vacuums decide. The run puts both sides' items in
// one physical order before each search.
func TestASearchReadsBothSidesItemsInOnePhysicalOrder(t *testing.T) {
	t.Parallel()
	item := func(turn int) *stub {
		s := newStub(t, `create table search_items (kind text not null, id text not null, issue_key text, name text not null, text text not null,
			written_at timestamptz not null, primary key (kind, id));`)
		s.mux.HandleFunc("POST /items", func(w http.ResponseWriter, r *http.Request) {
			s.answers(w, r, http.StatusCreated, `with written as (insert into search_items select 'issue', 'A-' || n, 'A-' || n, 'A toured issue', 'A toured issue',
				'2026-12-27T10:00:00Z'::timestamptz + n * interval '1 second' from generate_series(1, 9) n order by (n + $1) % 9) select '{}'::bytea`, turn)
		})
		s.mux.HandleFunc("GET /api/v2/search-results", func(w http.ResponseWriter, r *http.Request) {
			s.answers(w, r, http.StatusOK, `select convert_to(jsonb_agg(id order by written_at desc)::text, 'utf8') from (select * from search_items limit 4) best`)
		})
		return s
	}
	noneFound(t, sendTo(t, item(0), item(4), sidebyside.Request{Mount: "POST /items", Method: http.MethodPost, Target: "/items", Writes: true},
		sidebyside.Request{Mount: "GET /api/v2/search-results", Method: http.MethodGet, Target: "/api/v2/search-results?q=toured+issue"}))
}

// A token is made on each side with the request that answers it, so the run pairs the two tokens
// before it compares the row that holds their prefix and hash.
func TestATokenARequestMakesPairsTheRowThatHoldsItsHash(t *testing.T) {
	t.Parallel()
	maker := func(letter string) *stub {
		s := newStub(t, `create table agent_tokens (id uuid primary key default gen_random_uuid(), prefix text not null, token_hash bytea not null);`)
		token := "dsp_" + strings.Repeat(letter, 43)
		s.mux.HandleFunc("POST /tokens", func(w http.ResponseWriter, r *http.Request) {
			s.answers(w, r, http.StatusCreated, `insert into agent_tokens (prefix, token_hash) values (substr($1, 5, 8), sha256($1::text::bytea))
				returning convert_to(jsonb_build_object('id', id, 'prefix', prefix, 'token', $1::text)::text, 'utf8')`, token)
		})
		return s
	}
	noneFound(t, sendTo(t, maker("a"), maker("b"), sidebyside.Request{Mount: "POST /tokens", Method: http.MethodPost, Target: "/tokens", Writes: true}))
}

func TestTheWorldsRunSideBySideAndOneThatFailsEndsTheOthers(t *testing.T) {
	t.Parallel()
	arrived := make(chan struct{}, 3)
	all := make(chan struct{})
	go func() {
		for range 3 {
			<-arrived
		}
		close(all)
	}()
	_, err := runWorlds(t.Context(), []string{"reads", "writes", "hooks"}, func(ctx context.Context, k int, name string) (worldRun, error) {
		arrived <- struct{}{}
		select {
		case <-all:
		case <-testwait.Context(t).Done():
			return worldRun{}, errors.New("the other worlds did not start")
		}
		if name == "writes" {
			return worldRun{}, errors.New("its recorder stalled")
		}
		<-ctx.Done()
		return worldRun{}, ctx.Err()
	})
	if err == nil || err.Error() != `the world "writes": its recorder stalled` {
		t.Fatalf("the run ended %v, want the failure of the world writes", err)
	}
}

// The worlds run apart, so one that sent a side less than its recorder wrote, or nothing at all, would leave
// no trace in the run's totals: the report counts each world's lines on each side, and the run fails where a
// side was sent fewer.
func TestTheReportCountsWhatEachWorldSentEachSide(t *testing.T) {
	t.Parallel()
	world := func(name string, recorded, base, head int) worldRun {
		log := newRunLog(nil)
		log.Requests, log.Sent = make([]sidebyside.Request, recorded), [2]int{base, head}
		for k := range log.Requests {
			log.Requests[k].World = name
		}
		return worldRun{name: name, log: log}
	}
	whole := newReport(nil, nil, joinRuns([]worldRun{world("reads", 3, 3, 3), world("hooks", 0, 0, 0)}).log, scope{})
	text := whole.markdown()
	for _, line := range []string{"- reads: 3 lines recorded, 3 sent to the base and 3 to the head", "- hooks: nothing recorded, so nothing sent"} {
		if !strings.Contains(text, line) {
			t.Errorf("the report does not say %q:\n%s", line, text)
		}
	}
	if exit, why := whole.verdict(); exit != 0 {
		t.Errorf("worlds sent whole end the run %d, %q, want 0", exit, why)
	}
	short := newReport(nil, nil, joinRuns([]worldRun{world("reads", 3, 3, 3), world("writes", 2, 2, 1)}).log, scope{})
	if exit, why := short.verdict(); exit != 2 || !strings.Contains(why, "1 worlds of which a side was sent fewer lines than the recorder wrote") {
		t.Errorf("a world whose head was sent one line of two ends the run %d, %q, want 2 and why", exit, why)
	}
	left, right := newStub(t, ""), newStub(t, "")
	health := sidebyside.Request{Mount: "GET /health", Method: http.MethodGet, Target: "/health"}
	if sent := sendTo(t, left, right, health, health).Sent; sent != [2]int{2, 2} {
		t.Errorf("two requests sent to both sides count %v, want 2 on each", sent)
	}
}

// Each world numbers its requests from 0; the report numbers them through, in the order of the
// worlds, and keeps a difference at a world's boot or past its last request there.
func TestTheWorldsRunsAreNumberedThroughAsOne(t *testing.T) {
	t.Parallel()
	world := func(name, mount string, requests int, at ...int) worldRun {
		log := newRunLog(nil)
		for range requests {
			log.Requests = append(log.Requests, sidebyside.Request{World: name, Mount: mount})
		}
		for _, request := range at {
			log.Differences = append(log.Differences, comparison.Difference{Request: request, World: name, Where: "status"})
		}
		log.ServedOtherwise = []servedOtherwise{{Request: requests - 1}}
		log.Changed[name], log.Private["asks"] = true, [2]bool{name == "reads", name == "writes"}
		return worldRun{name: name, log: log, tables: []string{"asks", name}, windows: map[string]any{"of": name}}
	}
	whole := joinRuns([]worldRun{world("reads", "GET /a", 3, comparison.AtBoot, 2, 3), {name: "hooks", log: newRunLog(nil), windows: map[string]any{"of": "hooks"}}, world("writes", "PUT /b", 2, 0, 1, 2)})
	var at []int
	for _, found := range whole.log.Differences {
		at = append(at, found.Request)
	}
	if want := []int{comparison.AtBoot, 2, 5, 3, 4, 5}; !slices.Equal(at, want) {
		t.Errorf("the differences are charged to %v, want %v", at, want)
	}
	if served := whole.log.ServedOtherwise; len(served) != 2 || served[0].Request != 2 || served[1].Request != 4 {
		t.Errorf("served otherwise: %+v, want requests 2 and 4", served)
	}
	found := newReport(nil, whole.tables, whole.log, scope{})
	if found.Requests != 5 || !slices.Equal(found.Worlds, []string{"reads", "writes"}) || whole.log.Private["asks"] != [2]bool{true, false} ||
		!slices.Equal(whole.tables, []string{"asks", "reads", "writes"}) || len(whole.windows) != 3 {
		t.Errorf("the whole holds %d requests of %q, tables %q, windows %v, private rows %v, want the windows of all three worlds, and no table counted as private on both sides by two worlds",
			found.Requests, found.Worlds, whole.tables, whole.windows, whole.log.Private)
	}
	if found.Differences[2].Route != "(after the last request)" || found.Differences[3].Route != "PUT /b" {
		t.Errorf("the differences are charged to %q and %q", found.Differences[2].Route, found.Differences[3].Route)
	}
}

// One time of a world does not show how finely a side writes its times, and those of two worlds do.
func TestTheWorldsTogetherShowASideThatWritesItsTimesToFewerDigits(t *testing.T) {
	t.Parallel()
	world := func(name, base, head string) worldRun {
		log := newRunLog(nil)
		log.Requests = []sidebyside.Request{{World: name, Mount: "GET /a"}, {World: name, Mount: "GET /a"}}
		log.TimeForms = []comparison.TimeForm{{Route: "GET /a", Place: "body /at", Request: 1, Digits: [2]int{6, 3}, Times: [2][]string{{base}, {head}}}}
		return worldRun{name: name, log: log}
	}
	reads, writes := world("reads", "10:00:00.123456Z", "10:00:09.123Z"), world("writes", "10:01:00.123456Z", "10:01:09.456Z")
	if alone := joinRuns([]worldRun{reads}).log; len(alone.Differences) != 0 || len(alone.Passed) != 1 || alone.Passed[0].Count != 1 {
		t.Errorf("one world: differences %+v and passed %+v, want the place passed once", alone.Differences, alone.Passed)
	}
	if found := joinRuns([]worldRun{reads, writes}).log.Differences; len(found) != 1 || found[0].Where != "body /at" || found[0].Request != 1 {
		t.Errorf("two worlds: differences %+v, want one at body /at, charged to request 1", found)
	}
}

// Both sides agree about a part of the server that neither has, so the report names each part that no
// world which sent a request turns on.
func TestAPartOfTheServerThatNoWorldTurnsOnIsNotCovered(t *testing.T) {
	t.Parallel()
	world := func(requests int, unset ...string) worldRun {
		log := newRunLog(nil)
		log.Requests, log.Unset = make([]sidebyside.Request, requests), unset
		return worldRun{log: log}
	}
	for _, tc := range []struct {
		name  string
		runs  []worldRun
		named string
	}{
		{"off in each world", []worldRun{world(1, "SpecForm", "Answerer", "IssueCreateScope"), world(2, "Answerer", "SpecForm")}, "Answerer, SpecForm"},
		{"a world that sent nothing turns nothing on", []worldRun{world(0), world(1, "SpecForm")}, "SpecForm"},
		{"each on in some world", []worldRun{world(1, "SpecForm"), world(1, "Answerer")}, ""},
	} {
		whole := joinRuns(tc.runs)
		found := newReport(nil, whole.tables, whole.log, scope{})
		var why []string
		for _, left := range found.NotCovered {
			if left.What == "what a part of the server does that no world turns on" {
				why = append(why, left.Why)
			}
		}
		if named := strings.Join(why, "; "); (named == "") != (tc.named == "") || !strings.HasSuffix(named, tc.named) {
			t.Errorf("%s: the report names %q as unset, want %q", tc.name, named, tc.named)
		}
	}
}

// A drive that fails as it is recorded sends neither side anything, so its world ends with no
// difference: the world's own line names the failure, and the run fails.
func TestAWorldWhoseDrivesFailedSaysSoAsItEnds(t *testing.T) {
	t.Parallel()
	log := newRunLog(nil)
	log.Unbuilt = []sidebyside.Unbuilt{{World: "writes", Mount: "POST /hook", Reason: "its world would never settle"}}
	if said := log.failedDrives(); said != "" {
		t.Errorf("a world that leaves out a drive by design says %q, want nothing", said)
	}
	log.Unbuilt = append(log.Unbuilt, sidebyside.Unbuilt{World: "writes", Mount: "PATCH /asks", Reason: "its drive failed", Failed: true},
		sidebyside.Unbuilt{World: "writes", Mount: "GET /runs", Reason: "its drive failed", Failed: true})
	if said := log.failedDrives(); !strings.HasPrefix(said, "; 2 DRIVES FAILED") {
		t.Errorf("a world with two failed drives says %q, want their number", said)
	}
	found := newReport(nil, nil, log, scope{})
	if code, verdict := found.verdict(); code != 2 || !strings.Contains(verdict, "2 drives that failed on the recorder") {
		t.Errorf("a run with no difference and two failed drives ends %d, %q; want 2 and their number", code, verdict)
	}
	if said := found.markdown(); strings.Contains(said, "**No difference.**") || !strings.Contains(said, "**Exit 2: ") {
		t.Errorf("the report of a run that ends 2 with no difference does not say so in its headline:\n%s", said)
	}
}

// Two empty lists that agree show nothing where the recorder's held items, whatever emptied them, so
// the run names the request and exits 2. It names the outermost list that is empty on both sides, and
// no list that one side filled, or that held nothing on the recorder.
func TestAListTheRecorderFilledAndNeitherSideDoesFailsTheRun(t *testing.T) {
	t.Parallel()
	answering := func(body string) *stub {
		s := newStub(t, "")
		s.mux.HandleFunc("GET /found", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(body))
		})
		return s
	}
	asked := func(recorded string) sidebyside.Request {
		return sidebyside.Request{Mount: "GET /found", Caller: "cookie", Method: http.MethodGet, Target: "/found",
			Answer: &sidebyside.Answer{Status: http.StatusOK, Body: []byte(recorded)}}
	}
	const empty = `{"items":[],"total":0}`
	log := sendTo(t, answering(empty), answering(empty), asked(`{"items":[{"id":"a","labels":["x"]}],"total":1}`), asked(empty))
	if want := []emptied{{Request: 0, Route: "GET /found", Caller: "cookie", List: "/items"}}; !slices.Equal(log.Emptied, want) {
		t.Errorf("emptied lists: %+v, want %+v", log.Emptied, want)
	}
	found := newReport(nil, nil, log, scope{})
	if exit, why := found.verdict(); exit != 2 {
		t.Errorf("the run exits %d (%s), want 2", exit, why)
	}
	if summary := found.markdown(); !strings.Contains(summary, "request 0, GET /found as cookie: /items") {
		t.Errorf("the summary does not name the emptied list:\n%s", summary)
	}
	nested := `{"items":[{"id":"a","labels":[]},{"id":"b","labels":[]}]}`
	log = sendTo(t, answering(nested), answering(nested), asked(`{"items":[{"id":"b","labels":[]},{"id":"a","labels":["x"]}]}`))
	if want := []emptied{{Request: 0, Route: "GET /found", Caller: "cookie", List: "/items/*/labels"}}; !slices.Equal(log.Emptied, want) {
		t.Errorf("emptied lists: %+v, want %+v", log.Emptied, want)
	}
	log = sendTo(t, answering(nested), answering(`{"items":[{"id":"a","labels":[]},{"id":"b","labels":["x"]}]}`), asked(`{"items":[{"id":"b","labels":["x"]}]}`))
	if len(log.Emptied) != 0 {
		t.Errorf("emptied lists: %+v, want none: the head filled it, and the two differ", log.Emptied)
	}
}

// A drive named a window by the recorder's clock: up to a minute from then. The sides are asked later,
// for the window up to a minute from then on, the same on both; a time the drive did not read from its
// clock goes out as it was recorded, and a text named twice moves alike.
func TestATimeADriveReadFromTheRecordersClockMovesToTheSidesOwn(t *testing.T) {
	t.Parallel()
	const recorded, seeded = "2026-12-27T10:01:00Z", "2026-12-20T09:00:00Z"
	var asked [2][]string
	listening := func(which comparison.Side) *stub {
		s := newStub(t, "")
		s.mux.HandleFunc("POST /found", func(_ http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			asked[which] = append(asked[which], r.URL.Query().Get("to"), r.URL.Query().Get("from"), string(body))
		})
		return s
	}
	request := sidebyside.Request{Mount: "POST /found", Method: http.MethodPost, Target: "/found?from=2026-12-20T09%3A00%3A00Z&to=2026-12-27T10%3A01%3A00Z",
		Body: []byte(`{"through":"` + recorded + `"}`), Clock: []sidebyside.ClockTime{{Text: recorded, Offset: time.Minute, Layout: time.RFC3339}}}
	sent := time.Now()
	log := sendTo(t, listening(comparison.Base), listening(comparison.Head), request, request)
	if !slices.Equal(asked[comparison.Base], asked[comparison.Head]) || len(asked[comparison.Base]) != 6 {
		t.Fatalf("the base was asked %q and the head %q, want both the same, twice", asked[comparison.Base], asked[comparison.Head])
	}
	to, from, body := asked[comparison.Base][0], asked[comparison.Base][1], asked[comparison.Base][2]
	moved, err := time.Parse(time.RFC3339, to)
	if err != nil || moved.Sub(sent) < 58*time.Second || moved.Sub(sent) > 90*time.Second {
		t.Errorf("the window ends at %s, want a minute from when it was sent, %s", to, sent)
	}
	if from != seeded || body != `{"through":"`+to+`"}` {
		t.Errorf("the window starts at %s and the body is %s, want %s and the moved end", from, body, seeded)
	}
	if !slices.Equal(asked[comparison.Base][:3], asked[comparison.Base][3:]) {
		t.Errorf("the second request asks %q, want what the first did: %q", asked[comparison.Base][3:], asked[comparison.Base][:3])
	}
	if found := newReport(nil, nil, log, scope{}); found.MovedTimes != 2 || !strings.Contains(found.markdown(), "2 requests or replayed writes named a time") {
		t.Errorf("the report counts %d requests with a moved time, want 2, and says so", found.MovedTimes)
	}
}

// A drive's Setup stored a reservation of 15 minutes. The sides replay it later than that, and theirs
// ends 15 minutes from then; the time it was made, which lies behind the recorder's clock, stays, and so do
// a text that reads as a later time and a date past every clock.
func TestAReplayedRowsDeadlineLiesAsFarAheadOfTheRun(t *testing.T) {
	t.Parallel()
	const made, ends, titled, never = "2026-12-20T09:00:00.25+00:00", "2026-12-20T09:15:00.25+00:00", "2026-12-20T09:30:00+00:00", "9999-12-31T00:00:00+00:00"
	recorded := time.Date(2026, 12, 20, 9, 0, 1, 0, time.UTC)
	row := func(op string) sidebyside.Change {
		return sidebyside.Change{Table: "reservations", Op: op, Depth: 1, New: json.RawMessage(`{"id":"r","title":"` + titled + `","created_at":"` + made +
			`","expires_at":"` + ends + `","kept_until":"` + never + `"}`)}
	}
	times := map[string]bool{"reservations.created_at": true, "reservations.expires_at": true, "reservations.kept_until": true}
	deadlines, err := sidebyside.DeadlinesOf([]sidebyside.Change{row("INSERT"), {Table: "reservations", Op: "DELETE", Depth: 1, Old: row("").New}}, times, recorded)
	if err != nil {
		t.Fatal(err)
	}
	run := &runner{log: newRunLog(nil)}
	line := sidebyside.Request{Replay: []sidebyside.Change{row("INSERT")}, Clock: deadlines}
	moved := run.moveTimes(line)
	var stored struct {
		Title string    `json:"title"`
		Made  string    `json:"created_at"`
		Ends  time.Time `json:"expires_at"`
		Never string    `json:"kept_until"`
	}
	if err := json.Unmarshal(moved.Replay[0].New, &stored); err != nil {
		t.Fatal(err)
	}
	if left := time.Until(stored.Ends); stored.Title != titled || stored.Made != made || stored.Never != never || left < 14*time.Minute || left > 15*time.Minute {
		t.Errorf("the replayed row is %s, want it to end in 15 minutes, and its title %s, its making %s and its keeping %s as they were", moved.Replay[0].New, titled, made, never)
	}
	changed := row("UPDATE")
	changed.Old = changed.New
	again := run.moveTimes(sidebyside.Request{Replay: []sidebyside.Change{changed}, Clock: deadlines}).Replay[0]
	if string(again.Old) != string(moved.Replay[0].New) || string(again.New) != string(again.Old) {
		t.Errorf("a later write of the row holds %s and then %s, want the deadline the first replay stored", again.Old, again.New)
	}
	if string(line.Replay[0].New) != string(row("INSERT").New) {
		t.Errorf("moving a line's times changed the line itself: %s", line.Replay[0].New)
	}
}

// A drive that failed on the recorder was meant to be sent and was not, so the run fails, whatever the
// route's other drives were answered.
func TestADriveThatFailedOnTheRecorderFailsTheRun(t *testing.T) {
	t.Parallel()
	answered := func(mount string, setup, status int) sidebyside.Request {
		return sidebyside.Request{World: "writes", Mount: mount, Setup: setup, Answer: &sidebyside.Answer{Status: status}}
	}
	log := newRunLog(nil)
	log.Requests = []sidebyside.Request{answered("GET /files", 1, 201), answered("GET /files", 0, 200)}
	log.Unbuilt = []sidebyside.Unbuilt{{World: "hooks", Mount: "POST /hook", Reason: "no settle of its world after it would end"}}
	if exit, why := newReport(nil, nil, log, scope{}).verdict(); exit != 0 {
		t.Errorf("a hook sent nothing by design: exit %d (%s), want 0", exit, why)
	}
	log.Unbuilt = append(log.Unbuilt, sidebyside.Unbuilt{World: "writes", Mount: "GET /files", Step: "by its slug", Reason: "its tour step failed", Failed: true})
	found := newReport(nil, nil, log, scope{})
	if exit, why := found.verdict(); exit != 2 {
		t.Errorf("a failed step whose route another drive was served: exit %d (%s), want 2", exit, why)
	}
	if want := []notCovered{{What: "GET /files step by its slug", Why: "its tour step failed (on writes)"}}; !slices.Equal(found.Unproven, want) {
		t.Errorf("failed drives: %+v, want %+v", found.Unproven, want)
	}
}
