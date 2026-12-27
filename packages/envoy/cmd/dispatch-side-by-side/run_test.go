package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg"
)

const notesSchema = `
create table notes (id uuid primary key default gen_random_uuid(), body text not null, author text not null,
	made timestamptz not null default now(), written_by xid8 not null default pg_current_xact_id());
create table events (id bigserial primary key, issue_key text, artifact_id uuid, project_key text, seq int not null,
	type text not null, payload jsonb not null default '{}', created_at timestamptz not null default now());
create table digests (note uuid primary key references notes (id), words int not null);
create table untouched (key text primary key);
`

// notesServer is a server of notes: a write stores a note and its event and answers the note, and
// the settle digests each note the way digest says. Each side runs one, on a database of its own.
type notesServer struct {
	author  string
	event   bool
	digest  func(body string) int
	answers func(id, made string) any
}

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
	if _, err := installChangeLog(ctx, pool); err != nil {
		t.Fatal(err)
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
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	testcleanup.Add(t, control.Close)
	return &sideServers{
		worlds:  map[string]map[string]string{"notes": {"": served.URL}},
		control: control.URL,
		pools:   map[string]*pgxpool.Pool{"notes": pool},
		logged:  map[string]int64{},
	}
}

func wordsOf(body string) int { return len(body) }

func answerNote(id, made string) any { return map[string]string{"id": id, "made": made} }

var alike = notesServer{author: "alice", event: true, digest: wordsOf, answers: answerNote}

var notesRequests = []sidebyside.Request{
	{World: "notes", Mount: "POST /notes", Caller: "cookie", Method: http.MethodPost, Target: "/notes", Body: []byte(`{"body":"hello"}`), Writes: true},
	{World: "notes", Mount: "GET /health", Caller: "cookie", Method: http.MethodGet, Target: "/health"},
	{World: "notes", Mount: "POST /notes", Caller: "none", Method: http.MethodPost, Target: "/notes", Body: []byte(`{"body":"again"}`), Writes: true},
}

func runNotes(t *testing.T, left, right notesServer) *runLog {
	t.Helper()
	ctx := t.Context()
	sides := [2]*sideServers{startNotes(t, ctx, left), startNotes(t, ctx, right)}
	sides[head].which = head
	shapes, err := tableShapes(ctx, sides[base].pools["notes"])
	if err != nil {
		t.Fatal(err)
	}
	log := &runLog{Requests: notesRequests, Changed: map[string]bool{}, Owed: map[string]map[string]bool{}}
	r := &runner{cmp: newComparer(), client: newClient(), sides: sides, shapes: map[string]map[string]tableShape{"notes": worldShapes("notes", shapes)}, log: log}
	if err := r.sendAll(ctx, notesRequests, 0); err != nil {
		t.Fatal(err)
	}
	return log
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
	want := []difference{
		{Request: 0, Where: "event note.created #1 of issue ACME-1", Base: "written", Head: absent},
		{Request: 2, Where: "event note.created #2 of issue ACME-1", Base: "written", Head: absent},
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
	want := []difference{
		{Request: 0, Where: "body /draft", Base: absent, Head: "true"},
		{Request: 2, Where: "body /draft", Base: absent, Head: "true"},
	}
	if !slices.Equal(log.Differences, want) {
		t.Fatalf("differences: %+v, want %+v", log.Differences, want)
	}
}
