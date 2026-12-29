package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheIssueKeyCensusJudgesWhatEachWindowWrote(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	database := tour.database
	project := tour.project(t)
	key := nextIssueKey(t, database, project)
	issue := tour.issue(t)
	plant := func(statement string, args ...any) func(*testing.T) {
		return func(t *testing.T) {
			t.Helper()
			if _, err := database.Pool.Exec(context.Background(), statement, args...); err != nil {
				t.Fatalf("plant %q: %v", statement, err)
			}
		}
	}
	event := func(payload string) func(*testing.T) {
		return plant(`insert into events (project_key, seq, type, actor, payload, notify)
			select $1, coalesce(max(seq), 0) + 1, 'plant', '{}', $2::jsonb, false from events where project_key = $1`, project, payload)
	}
	claim := `{"claim": "` + claimTokenOf(key, "implementer") + `"}`
	for _, window := range []struct {
		name    string
		repeats int
		writes  []string
		used    string
		send    func(*testing.T)
		want    []string
	}{
		{name: "a window with no request", repeats: 3, send: func(*testing.T) {}},
		{name: "a window with a GET", repeats: 3, send: func(t *testing.T) {
			t.Helper()
			if read := dispatchRequest(t, tour.handler, http.MethodGet, "/api/v2/issues/"+issue.Key, nil, "alice"); read.Code != http.StatusOK {
				t.Fatalf("read %s: status=%d body=%s", issue.Key, read.Code, read.Body.String())
			}
		}},
		{name: "a written row without the key", send: plant(`insert into refs (from_kind, from_id, to_kind, to_id)
			values ('plant', gen_random_uuid()::text, 'issue', 'NONE-1')`), want: []string{"changed table refs"}},
		{name: "the row of the session that the request uses", used: "ses-census-writer",
			send: plant(`insert into agent_sessions (id) values ('ses-census-writer')`)},
		{name: "the row of another session", used: "ses-census-writer",
			send: plant(`insert into agent_sessions (id) values ('ses-census-other')`), want: []string{"changed table agent_sessions"}},
		{name: "a claim token outside the tables it writes", send: event(claim), want: []string{"changed table events", "events.payload = "}},
		{name: "a claim token in a table it writes", writes: []string{"events"}, send: event(claim), want: []string{"left in the tables it writes events.payload = "}},
		{name: "the key after an ampersand in a table it writes", writes: []string{"events"}, send: event(`{"page": "a&` + key + `"}`),
			want: []string{"left in the tables it writes events.payload = "}},
		{name: "a longer key in a table it writes", writes: []string{"events"}, send: event(`{"issue": "` + key + `0"}`)},
		{name: "the key in a bytea value of a table it writes", writes: []string{"request_keys"}, send: plant(`insert into request_keys
			(login, idempotency_key, request_digest, method, path, leased_at, status, response)
			values ('alice', gen_random_uuid()::text, 'plant', 'POST', '/api/v2/plant', null, 200, convert_to($1, 'UTF8'))`,
			`{"issue": "`+key+`"}`), want: []string{"request_keys.response = "}},
		{name: "detached work that queues on the key's owner lock", send: func(t *testing.T) {
			t.Helper()
			started := tour.served.detached.Go(func() {
				ctx := context.Background()
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					return
				}
				defer func() { _ = tx.Rollback(ctx) }()
				_ = store.LockOwner(ctx, tx, store.IssueOwner(key))
			})
			if !started {
				t.Fatal("the test server's detached work has stopped taking work")
			}
		}, want: []string{"queued behind " + key + "'s owner lock"}},
	} {
		t.Run(window.name, func(t *testing.T) {
			for range max(window.repeats, 1) {
				opened := openKeyWindow(t, key, window.writes, tour.served)
				window.send(t)
				found, _ := opened.problems(t, nil, "", "", window.used)
				opened.hold.Release()
				problems := strings.Join(found, "; ")
				if len(window.want) == 0 && problems != "" {
					t.Fatalf("the census judged %s: %s, want nothing", window.name, problems)
				}
				for _, want := range window.want {
					if !strings.Contains(problems, want) {
						t.Fatalf("the census judged %s: %q, want %q in it", window.name, problems, want)
					}
				}
			}
		})
	}
}

func nextIssueKey(t testing.TB, database *store.Store, project string) string {
	t.Helper()
	var next int64
	if err := database.Pool.QueryRow(context.Background(), `select next_number from projects where key = $1`, project).Scan(&next); err != nil {
		t.Fatalf("read %s's next issue number: %v", project, err)
	}
	for ; ; next++ {
		key := fmt.Sprintf("%s-%d", project, next)
		var taken bool
		if err := database.Pool.QueryRow(context.Background(), `select exists (select 1 from issues where key = $1)`, key).Scan(&taken); err != nil {
			t.Fatalf("read whether %s is an issue: %v", key, err)
		}
		if !taken {
			return key
		}
	}
}

func holdKeyOwner(t *testing.T, database *store.Store, key string) *lockstep.Hold {
	t.Helper()
	return lockstep.HoldOwner(t, database, &lockstep.Hold{Name: key + "'s owner lock"}, store.IssueOwner(key))
}

func answeredWhileHeld(t *testing.T, deps Deps, key string, request *http.Request, what string) *httptest.ResponseRecorder {
	t.Helper()
	handler, pid := oneConnectionHandler(t, deps)
	hold := holdKeyOwner(t, deps.System, key)
	defer hold.Release()
	return answeredAtOnce(t, hold, handler, pid, request, what)
}

func answeredAtOnce(t *testing.T, hold *lockstep.Hold, handler http.Handler, pid uint32, request *http.Request, what string) *httptest.ResponseRecorder {
	t.Helper()
	answer, early := storetest.WaitForQueuedBehind(t, hold.Tx, pid, startResultRequest(handler, request))
	if !early {
		t.Fatalf("%s queued behind %s, want its answer at once", what, hold.Name)
	}
	return answer
}

type windowState struct {
	tables   map[string]string
	proofs   map[dpopProof]bool
	owners   map[string]bool
	sessions map[string]string
}

func readWindowState(t *testing.T, database *store.Store) windowState {
	t.Helper()
	return windowState{tables: databaseFingerprint(t, database), proofs: dpopProofRows(t, database), owners: sessionOwnerRows(t, database),
		sessions: agentSessionRows(t, database)}
}

func agentSessionRows(t *testing.T, database *store.Store) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select s.id, s::text from agent_sessions s`)
	if err != nil {
		t.Fatalf("read agent_sessions: %v", err)
	}
	held := map[string]string{}
	var id, row string
	if _, err := pgx.ForEachRow(rows, []any{&id, &row}, func() error { held[id] = row; return nil }); err != nil {
		t.Fatalf("read agent_sessions: %v", err)
	}
	return held
}

type keyWindow struct {
	database *store.Store
	servers  []*server
	hold     *lockstep.Hold
	key      keyNaming
	writes   []string
	before   windowState
	named    []string
}

func openKeyWindow(t *testing.T, key string, writes []string, served *server, calls ...*server) *keyWindow {
	t.Helper()
	window := &keyWindow{database: served.deps.System, servers: append([]*server{served}, calls...), key: newKeyNaming(key), writes: writes}
	window.hold = holdKeyOwner(t, window.database, key)
	if queued := window.drain(t); queued != "" {
		t.Fatalf("before the window opened, %s", queued)
	}
	window.before = readWindowState(t, window.database)
	window.named = window.key.values(t, window.database, writes)
	return window
}

func (w *keyWindow) since(state windowState) *keyWindow {
	return &keyWindow{database: w.database, servers: w.servers, hold: w.hold, key: w.key, before: state}
}

func (w *keyWindow) drain(t *testing.T) string {
	t.Helper()
	idle := make(chan struct{})
	go func() {
		for _, served := range w.servers {
			served.detached.Wait()
		}
		close(idle)
	}()
	queued := testwait.Until(t, "the detached work of the servers that answered to end, or a backend to queue behind "+w.hold.Name+" (the backends queued)", func() (int, bool) {
		select {
		case <-idle:
			return 0, true
		default:
		}
		waiting, err := storetest.LockWaiters(context.Background(), w.hold.Tx)
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting > 0
	})
	if queued > 0 {
		return fmt.Sprintf("its work queued behind %s: %d backends wait for it", w.hold.Name, queued)
	}
	for _, served := range w.servers {
		awaitBackgroundWrites(t, served)
	}
	awaitRelayAndOutboxIdle(t, w.database)
	return ""
}

func partitionsOf(t *testing.T, database *store.Store, tables []string) []string {
	t.Helper()
	if len(tables) == 0 {
		return nil
	}
	rows, err := database.Pool.Query(context.Background(), `
		select part.relname from pg_inherits i
		join pg_class part on part.oid = i.inhrelid
		join pg_class parent on parent.oid = i.inhparent
		join pg_namespace n on n.oid = parent.relnamespace
		where n.nspname = 'public' and parent.relname = any($1)`, tables)
	if err != nil {
		t.Fatalf("read the partitions of %v: %v", tables, err)
	}
	parts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the partitions of %v: %v", tables, err)
	}
	return parts
}

// problems judges what the window wrote. used is the session that the request proves or names as its writer: Dispatch
// records that use before it looks for what the request is about, so a refused request can change that session's row.
func (w *keyWindow) problems(t *testing.T, sending *http.Request, tie, keptRun, used string) ([]string, windowState) {
	t.Helper()
	if queued := w.drain(t); queued != "" {
		return []string{queued}, windowState{}
	}
	after := readWindowState(t, w.database)
	judgedBefore, judgedAfter := maps.Clone(w.before.tables), maps.Clone(after.tables)
	if maps.Equal(withoutSession(w.before.sessions, used), withoutSession(after.sessions, used)) {
		judgedAfter["agent_sessions"] = judgedBefore["agent_sessions"]
	}
	for _, table := range append(slices.Clone(w.writes), partitionsOf(t, w.database, w.writes)...) {
		delete(judgedBefore, table)
		delete(judgedAfter, table)
	}
	var proof dpopProof
	carried := false
	if sending != nil {
		proof, carried = dpopProofOf(t, sending)
	}
	problems := refusedWriteProblems(judgedBefore, judgedAfter, w.before.proofs, after.proofs, w.before.owners, after.owners, proof, carried, tie)
	named := w.key.values(t, w.database, w.writes)
	if keptRun != "" {
		kept, problem := w.keptContext(t, keptRun)
		if problem != "" {
			problems = append(problems, problem)
		}
		if index := slices.Index(named, kept); kept != "" && index >= 0 {
			named = slices.Delete(named, index, index+1)
		}
	}
	held := map[string]int{}
	for _, value := range w.named {
		held[value]++
	}
	var left []string
	for _, value := range named {
		if held[value] > 0 {
			held[value]--
			continue
		}
		left = append(left, value)
	}
	if len(left) > 0 {
		problems = append(problems, "left in the tables it writes "+strings.Join(left, "; "))
	}
	if len(problems) > 0 {
		var changed []string
		for _, table := range slices.Sorted(maps.Keys(after.tables)) {
			if w.before.tables[table] != after.tables[table] {
				changed = append(changed, table)
			}
		}
		problems = append(problems, fmt.Sprintf("the values naming %s in the tables it changed: %s", w.key.key,
			strings.Join(w.key.values(t, w.database, changed), "; ")))
	}
	return problems, after
}

func withoutSession(rows map[string]string, session string) map[string]string {
	rest := maps.Clone(rows)
	delete(rest, session)
	return rest
}

func (w *keyWindow) keptContext(t *testing.T, run string) (string, string) {
	t.Helper()
	var runContext map[string]any
	if err := w.database.Pool.QueryRow(context.Background(), `select context from going_runs where id::text = $1`, run).Scan(&runContext); err != nil {
		return "", fmt.Sprintf("read the context of its run %q: %v", run, err)
	}
	if issue, _ := runContext["issue"].(string); issue != w.key.key {
		return "", fmt.Sprintf("kept %q as the context.issue of its run %q, want %s", issue, run, w.key.key)
	}
	rest := maps.Clone(runContext)
	delete(rest, "issue")
	if text, readable := readableText(rest); readable && w.key.in(text) {
		return "", ""
	}
	text, _ := readableText(runContext)
	return namedValue("going_runs", "context", text), ""
}

func namedValue(table, column, text string) string {
	return table + "." + column + " = " + text
}

type keyNaming struct {
	key     string
	pattern *regexp.Regexp
}

func newKeyNaming(key string) keyNaming {
	return keyNaming{key: key, pattern: regexp.MustCompile(`(^|[^a-z0-9]|\\u[0-9a-f]{4}|\\[bfnrt])` + regexp.QuoteMeta(strings.ToLower(key)) + `($|[^0-9])`)}
}

func (n keyNaming) in(text string) bool { return n.pattern.MatchString(strings.ToLower(text)) }

func (n keyNaming) values(t *testing.T, database *store.Store, tables []string) []string {
	t.Helper()
	var named []string
	for _, table := range tables {
		rows, err := database.Pool.Query(context.Background(), "select * from "+pgx.Identifier{"public", table}.Sanitize())
		if err != nil {
			t.Fatalf("read %s: %v", table, err)
		}
		columns := rows.FieldDescriptions()
		for rows.Next() {
			row, err := rows.Values()
			if err != nil {
				t.Fatalf("read a row of %s: %v", table, err)
			}
			for index, value := range row {
				if text, readable := readableText(value); readable && n.in(text) {
					named = append(named, namedValue(table, columns[index].Name, text))
				}
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read %s: %v", table, err)
		}
	}
	slices.Sort(named)
	return named
}

func readableText(value any) (string, bool) {
	switch value := value.(type) {
	case nil:
		return "", false
	case string:
		return value, true
	case []byte:
		return string(value), utf8.Valid(value)
	case map[string]any, []any:
		encoded, err := json.Marshal(value)
		return string(encoded), err == nil
	}
	return fmt.Sprint(value), true
}
