package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside/comparison"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg"
)

const notesSchema = `
create table notes (id uuid primary key default gen_random_uuid(), body text not null, author text not null,
	made timestamptz not null default now(), written_by xid8 not null default pg_current_xact_id());
create table events (id bigserial primary key, issue_key text, artifact_id uuid, project_key text, seq int not null,
	type text not null, payload jsonb not null default '{}', created_at timestamptz not null default now());
create table digests (note uuid primary key references notes (id), words int not null, recounted boolean not null default false);
create table untouched (key text primary key, written_by text not null default 'the trigger');
create table marks (note uuid not null references notes (id), label text primary key);
create schema notes_outside;
create table notes_outside.woken (label text not null);
create function marks_tag() returns trigger language plpgsql as $$
begin
	insert into untouched (key) values (new.label);
	insert into notes_outside.woken (label) values (new.label);
	return null;
end $$;
create trigger marks_tag after insert on marks for each row execute function marks_tag();
`

type notesServer struct {
	author  string
	event   bool
	digest  func(body string) int
	answers func(id, made string) any
	found   *atomic.Int32
	recount func(words int) int
	drafts  bool
}

const draftedNotes = `
create function notes_drafted() returns trigger language plpgsql as $$
begin
	if tg_when = 'BEFORE' then
		new.author := 'draft of ' || new.author;
		return new;
	end if;
	update notes set author = substr(new.author, length('draft of ') + 1) where id = new.id;
	return null;
end $$;
create trigger draft before insert on notes for each row execute function notes_drafted();
create trigger zzz_finish after insert on notes for each row execute function notes_drafted();
`

func startNotes(t *testing.T, ctx context.Context, server notesServer) *sideServers {
	t.Helper()
	pool, err := pgxpool.New(ctx, testpg.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, pool.Close)
	if _, err := pool.Exec(ctx, notesSchema); err != nil {
		t.Fatalf("make the notes schema: %v", err)
	}
	if _, err := sidebyside.InstallChangeLog(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if server.drafts {
		if _, err := pool.Exec(ctx, draftedNotes); err != nil {
			t.Fatalf("have the notes drafted: %v", err)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /notes", func(w http.ResponseWriter, r *http.Request) {
		var input struct{ Body string }
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		var id, made string
		if err := pool.QueryRow(r.Context(), `insert into notes (body, author) values ($1, $2) returning id::text, to_jsonb(made) #>> '{}'`,
			input.Body, server.author).Scan(&id, &made); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if server.event {
			if _, err := pool.Exec(r.Context(), `insert into events (issue_key, seq, type, payload)
				select 'ACME-1', coalesce(max(seq), 0) + 1, 'note.created', jsonb_build_object('note', $1::text) from events where issue_key = 'ACME-1'`, id); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(server.answers(id, made))
	})
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	mux.HandleFunc("GET /notes/{id}", func(w http.ResponseWriter, r *http.Request) {
		var body string
		if err := pool.QueryRow(r.Context(), `select body from notes where id::text = $1`, r.PathValue("id")).Scan(&body); err != nil {
			http.Error(w, `{"code":"NOTE_NOT_FOUND"}`, http.StatusNotFound)
			return
		}
		if server.found != nil {
			server.found.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"body": body})
	})
	served := httptest.NewServer(mux)
	testcleanup.Add(t, served.Close)
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/settle" {
			rows, err := pool.Query(r.Context(), `select n.id::text, n.body from notes n left join digests d on d.note = n.id where d.note is null`)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			type owed struct{ id, body string }
			var notes []owed
			for rows.Next() {
				var note owed
				if err := rows.Scan(&note.id, &note.body); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				notes = append(notes, note)
			}
			rows.Close()
			for _, note := range notes {
				if _, err := pool.Exec(r.Context(), `insert into digests (note, words) values ($1::uuid, $2)`, note.id, server.digest(note.body)); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
			}
			if len(notes) == 0 && server.recount != nil {
				rows, err := pool.Query(r.Context(), `select note::text, words from digests where not recounted`)
				if err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				counted, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([2]any, error) {
					var note string
					var words int
					err := row.Scan(&note, &words)
					return [2]any{note, words}, err
				})
				if err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				for _, digest := range counted {
					if _, err := pool.Exec(r.Context(), `update digests set words = $2, recounted = true where note = $1::uuid`,
						digest[0], server.recount(digest[1].(int))); err != nil {
						http.Error(w, err.Error(), http.StatusInternalServerError)
						return
					}
				}
			}
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	testcleanup.Add(t, control.Close)
	s := newSide(comparison.Base)
	s.servers, s.control, s.pool = map[string]string{"": served.URL}, control.URL, pool
	return s
}

func wordsOf(body string) int { return len(body) }

// The recount is work the digest's write starts: it runs in the settle after the one that wrote the
// digest. The run settles in rounds until a round finds no new change, so the recount is charged
// to the write that owed it.
func TestWorkAnEarlierSettleStartsIsChargedToTheWriteThatOwedIt(t *testing.T) {
	t.Parallel()
	left, right := alike, alike
	left.recount = func(words int) int { return words * 10 }
	right.recount = func(words int) int { return words * 11 }
	log := runNotes(t, left, right)
	var charged []int
	for _, found := range log.Differences {
		if found.Where == "table digests column words" {
			charged = append(charged, found.Request)
		}
	}
	if !slices.Equal(charged, []int{0, 2}) {
		t.Fatalf("the recounts' differences are charged to requests %v, want 0 and 2, the writes whose digests owed them: %+v", charged, log.Differences)
	}
}

func answerNote(id, made string) any { return map[string]string{"id": id, "made": made} }

var alike = notesServer{author: "alice", event: true, digest: wordsOf, answers: answerNote}

var notesRequests = []sidebyside.Request{
	{World: "notes", Mount: "POST /notes", Caller: "cookie", Method: http.MethodPost, Target: "/notes", Body: []byte(`{"body":"hello"}`), Writes: true},
	{World: "notes", Mount: "GET /health", Caller: "cookie", Method: http.MethodGet, Target: "/health"},
	{World: "notes", Mount: "POST /notes", Caller: "none", Method: http.MethodPost, Target: "/notes", Body: []byte(`{"body":"again"}`), Writes: true},
}

func runNotes(t *testing.T, left, right notesServer) *runLog {
	t.Helper()
	return runRequests(t, left, right, notesRequests)
}

func runRequests(t *testing.T, left, right notesServer, requests []sidebyside.Request) *runLog {
	t.Helper()
	ctx := t.Context()
	return sendOn(t, [2]*sideServers{startNotes(t, ctx, left), startNotes(t, ctx, right)}, requests)
}

func sendOn(t *testing.T, sides [2]*sideServers, requests []sidebyside.Request) *runLog {
	t.Helper()
	ctx := t.Context()
	sides[comparison.Head].which = comparison.Head
	shapes, err := tableShapes(ctx, sides[comparison.Base].pool)
	if err != nil {
		t.Fatal(err)
	}
	log := newRunLog(nil)
	log.Requests = requests
	r := &runner{cmp: newComparer(), client: newClient(), sides: sides, shapes: shapes, log: log, world: requests[0].World}
	if err := r.sendAll(ctx, requests); err != nil {
		t.Fatal(err)
	}
	return log
}

// A Setup marks the note an earlier request made, and writes an event, through the store: the
// recorder's change log holds the mark, the row the mark's trigger wrote, and the event. The run
// writes the mark and the event on each side, the note named by that side's own id and the event
// numbered from that side's sequence, and the mark's trigger writes its row once, as on the recorder.
// A row that names the event by a number, which no foreign key says, takes that side's number of it.
func TestASetupsStoreWriteIsReplayedOnEachSideWithThatSidesOwnIDs(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const recorded = "5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01"
	requests := []sidebyside.Request{
		{World: "notes", Mount: "GET /notes/{id}", Caller: "cookie", Setup: 1, Method: http.MethodPost,
			Target: "/notes", Body: []byte(`{"body":"hello"}`), Writes: true,
			Answer: &sidebyside.Answer{Status: http.StatusCreated, Body: []byte(`{"id":"` + recorded + `","made":"2026-12-27T10:00:00Z"}`)}},
		{World: "notes", Mount: "GET /notes/{id}", Caller: "cookie", Setup: 2, Replay: []sidebyside.Change{
			{Table: "marks", Op: "INSERT", New: json.RawMessage(`{"note":"` + recorded + `","label":"private"}`), Depth: 1},
			{Table: "untouched", Op: "INSERT", New: json.RawMessage(`{"key":"private"}`), Depth: 2},
			{Table: "events", Op: "INSERT", New: json.RawMessage(`{"id":1,"issue_key":"ACME-1","seq":2,"type":"note.marked","payload":{},"created_at":"2026-12-27T10:00:01Z"}`), Depth: 1},
			{Table: "recipients_written", Op: "INSERT", New: json.RawMessage(`{"event_id":1}`), Depth: 1},
		}},
	}
	sides := [2]*sideServers{startNotes(t, ctx, alike), startNotes(t, ctx, alike)}
	for _, s := range sides {
		if _, err := s.pool.Exec(ctx, `create table recipients_written (event_id bigint primary key)`); err != nil {
			t.Fatal(err)
		}
	}
	log := sendOn(t, sides, requests)
	if len(log.Differences) != 0 {
		t.Fatalf("differences: %+v, want none", log.Differences)
	}
	for which, s := range sides {
		var marked, tagged, woken, events, recipients int
		if err := s.pool.QueryRow(ctx, `
			select (select count(*) from marks join notes on notes.id = marks.note), (select count(*) from untouched where key = 'private'),
				(select count(*) from notes_outside.woken), (select count(distinct id) from events),
				(select count(*) from recipients_written join events on events.id = event_id where type = 'note.marked')`).Scan(&marked, &tagged, &woken, &events, &recipients); err != nil {
			t.Fatal(err)
		}
		if marked != 1 || tagged != 1 || woken != 1 || events != 2 {
			t.Fatalf("the %s holds %d marks of its own note, %d tag rows, %d woken rows and %d events, want one, one, one and two: "+
				"the mark's trigger runs once and the replayed event takes the side's next number", comparison.Side(which), marked, tagged, woken, events)
		}
		if recipients != 1 {
			t.Errorf("the %s holds %d rows that name its replayed event, want one: the row takes the event's number on that side", comparison.Side(which), recipients)
		}
	}
	if replayed := newReport(nil, nil, log, scope{}).Replayed; len(replayed) != 1 || replayed[0].What != "GET /notes/{id}" {
		t.Fatalf("the report names %+v as replayed, want the drive of GET /notes/{id}", replayed)
	}
	if log.Changed["marks"] || !log.Changed["notes"] {
		t.Fatalf("a request changed %v, want notes and not marks, which only the replay wrote", log.Changed)
	}
}

// A Setup can write in one statement a row and the row that its trigger also writes, and the recorder
// then holds the statement's. Each side ends with that row, though its trigger made one first. A row
// that stood before the replay still stops the run.
func TestARowASetupWroteTakesThePlaceOfItsTriggersRow(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := startNotes(t, ctx, alike)
	shapes, err := tableShapes(ctx, s.pool)
	if err != nil {
		t.Fatal(err)
	}
	var note string
	if err := s.pool.QueryRow(ctx, `insert into notes (body, author) values ('hello', 'alice') returning id::text`).Scan(&note); err != nil {
		t.Fatal(err)
	}
	mark := sidebyside.Change{Table: "marks", Op: "INSERT", New: json.RawMessage(`{"note":"` + note + `","label":"private"}`), Depth: 1}
	own := sidebyside.Change{Table: "untouched", Op: "INSERT", New: json.RawMessage(`{"key":"private","written_by":"the setup"}`), Depth: 1}
	if unheld, err := s.replay(ctx, []sidebyside.Change{mark, own}, shapes); err != nil || len(unheld) > 0 {
		t.Fatalf("the replay of a row and its trigger's: %v, unheld %q", err, unheld)
	}
	var writers string
	if err := s.pool.QueryRow(ctx, `select string_agg(written_by, ' and ') from untouched where key = 'private'`).Scan(&writers); err != nil {
		t.Fatal(err)
	}
	if writers != "the setup" {
		t.Errorf("the row is written by %q, want the setup", writers)
	}
	if _, err := s.replay(ctx, []sidebyside.Change{own}, shapes); err == nil || !strings.Contains(err.Error(), "duplicate key") {
		t.Errorf("the replay of a row that the side held before it: %v, want the duplicate key", err)
	}
}

// A replayed note owes a digest, as a served one does; the run settles after the replay too, so the
// digest is charged to the replay.
func TestWorkAReplayStartsIsChargedToTheReplay(t *testing.T) {
	t.Parallel()
	faulty := alike
	faulty.digest = func(body string) int { return len(body) + 1 }
	requests := []sidebyside.Request{
		{World: "notes", Mount: "GET /notes/{id}", Caller: "cookie", Replay: []sidebyside.Change{
			{Table: "notes", Op: "INSERT", New: json.RawMessage(`{"id":"5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01","body":"hello","author":"alice"}`), Depth: 1},
		}},
		{World: "notes", Mount: "GET /health", Caller: "cookie", Method: http.MethodGet, Target: "/health"},
	}
	log := runRequests(t, alike, faulty, requests)
	want := []comparison.Difference{{Request: 0, Where: "table digests column words", Row: "note=5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01", Base: "5", Head: "6"}}
	if !slices.Equal(log.Differences, want) {
		t.Fatalf("differences: %+v, want %+v", log.Differences, want)
	}
}

func TestARequestTheBaseAnswersOtherwiseThanTheRecorderIsAFailureOfTheRun(t *testing.T) {
	t.Parallel()
	requests := []sidebyside.Request{
		{World: "notes", Mount: "POST /notes", Caller: "outsider", Method: http.MethodPost, Target: "/notes", Body: []byte(`{"body":"hello"}`),
			Writes: true, Answer: &sidebyside.Answer{Status: http.StatusNotFound}},
	}
	log := runRequests(t, alike, alike, requests)
	want := []servedOtherwise{{Request: 0, Route: "POST /notes", Caller: "outsider", Recorded: http.StatusNotFound, Served: http.StatusCreated}}
	if !slices.Equal(log.ServedOtherwise, want) {
		t.Fatalf("served otherwise: %+v, want %+v", log.ServedOtherwise, want)
	}
}

func TestASetupRequestThatDiffersIsNamedByItsOwnPositionAndTheStepGetsEachSidesID(t *testing.T) {
	t.Parallel()
	const recorded = "5b0e1c2a-8f00-4d8e-9a64-0f6a3e7d1c01"
	requests := []sidebyside.Request{
		{World: "notes", Mount: "GET /notes/{id}", Step: "read a note", Caller: "cookie", Setup: 1, Method: http.MethodPost,
			Target: "/notes", Body: []byte(`{"body":"hello"}`), Writes: true,
			Answer: &sidebyside.Answer{Status: http.StatusCreated, Body: []byte(`{"id":"` + recorded + `","made":"2026-12-27T10:00:00Z"}`)}},
		{World: "notes", Mount: "GET /notes/{id}", Step: "read a note", Caller: "cookie", Method: http.MethodGet, Target: "/notes/" + recorded},
	}
	left, right := alike, alike
	right.author = "bob"
	left.found, right.found = new(atomic.Int32), new(atomic.Int32)
	log := runRequests(t, left, right, requests)
	if len(log.Differences) != 1 || log.Differences[0].Request != 0 || log.Differences[0].Where != "table notes column author" {
		t.Fatalf("differences: %+v, want one, the author the Setup's request stored, charged to it", log.Differences)
	}
	if left.found.Load() != 1 || right.found.Load() != 1 {
		t.Fatalf("the step found the note %d times on the base and %d on the head, want once on each: it names each side's own id", left.found.Load(), right.found.Load())
	}
	charged := newReport(nil, nil, log, scope{}).Differences[0]
	if charged.Setup != 1 || charged.Step != "read a note" || charged.Route != "GET /notes/{id}" {
		t.Fatalf("the report charges the difference to %+v, want the first Setup request of the step read a note", charged)
	}
}

func TestTwoServersThatStoreAlikeDifferInNothingThoughTheirIDsAndTimesDo(t *testing.T) {
	t.Parallel()
	log := runNotes(t, alike, alike)
	if len(log.Differences) != 0 {
		t.Fatalf("differences: %+v", log.Differences)
	}
	if want := []string{"digests", "events", "notes"}; !slices.Equal(slices.Sorted(func(yield func(string) bool) {
		for table := range log.Changed {
			if !yield(table) {
				return
			}
		}
	}), want) {
		t.Fatalf("changed tables: %v, want %v", log.Changed, want)
	}
}

func TestAWriteThatStoresAnotherValueIsNamedByItsRequestTableAndColumn(t *testing.T) {
	t.Parallel()
	faulty := alike
	faulty.author = "bob"
	log := runNotes(t, alike, faulty)
	var named []string
	for _, found := range log.Differences {
		named = append(named, found.Where)
		if found.Where == "table notes column author" && (found.Request != 0 && found.Request != 2 || found.Base != `"alice"` || found.Head != `"bob"`) {
			t.Errorf("the author's difference: %+v, want request 0 or 2, alice on the base, bob on the head", found)
		}
	}
	if want := []string{"table notes column author", "table notes column author"}; !slices.Equal(named, want) {
		t.Fatalf("differences: %+v, want the author of each write's note", log.Differences)
	}
}

func TestAnEventAWriteLeavesOutIsNamedByTheRequest(t *testing.T) {
	t.Parallel()
	faulty := alike
	faulty.event = false
	log := runNotes(t, alike, faulty)
	want := []comparison.Difference{
		{Request: 0, Where: "event note.created #1 of issue ACME-1", Base: "written", Head: comparison.Absent},
		{Request: 2, Where: "event note.created #2 of issue ACME-1", Base: "written", Head: comparison.Absent},
	}
	if !slices.Equal(log.Differences, want) {
		t.Fatalf("differences: %+v, want %+v", log.Differences, want)
	}
}

func TestWorkTheSettleFinishesIsChargedToTheRequestThatOwedIt(t *testing.T) {
	t.Parallel()
	faulty := alike
	faulty.digest = func(body string) int { return len(body) + 1 }
	log := runNotes(t, alike, faulty)
	if len(log.Differences) != 2 || log.Differences[0].Request != 0 || log.Differences[0].Where != "table digests column words" ||
		log.Differences[1].Request != 2 || log.Differences[0].Base != "5" || log.Differences[0].Head != "6" {
		t.Fatalf("differences: %+v, want the digest's words of request 0 and of request 2", log.Differences)
	}
}

func TestAnAnswerFieldThatDiffersIsNamedByItsRequestAndPointer(t *testing.T) {
	t.Parallel()
	faulty := alike
	faulty.answers = func(id, made string) any { return map[string]any{"id": id, "made": made, "draft": true} }
	log := runNotes(t, alike, faulty)
	want := []comparison.Difference{
		{Request: 0, Where: "body /draft", Base: comparison.Absent, Head: "true"},
		{Request: 2, Where: "body /draft", Base: comparison.Absent, Head: "true"},
	}
	if !slices.Equal(log.Differences, want) {
		t.Fatalf("differences: %+v, want %+v", log.Differences, want)
	}
}
