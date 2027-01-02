package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

const (
	countedServer = "00000000-0000-4000-8000-0000000000a1"
	olderServer   = "00000000-0000-4000-8000-0000000000b2"
)

func registerServer(t *testing.T, database *store.Store, instance, commit string, records bool) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `insert into server_processes (instance, commit, signing_keys, owner_lock_protocol) values ($1, $2, '{fingerprint}', $3)`,
		instance, commit, store.OwnerLockProtocol); err != nil {
		t.Fatal(err)
	}
	if !records {
		return
	}
	if _, err := database.Pool.Exec(context.Background(), `insert into server_process_session_recording (instance, session_recording) values ($1, 1)`, instance); err != nil {
		t.Fatal(err)
	}
}

func endKeyFill(t *testing.T, database *store.Store) {
	t.Helper()
	if err := database.NameKeyFillSteps(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `with ended as (update key_fills set started_at = now(), done_at = now())
		update key_fill_control set paused = false`); err != nil {
		t.Fatal(err)
	}
}

func uncountedKeys(t *testing.T, database *store.Store, gone ...string) (int, string) {
	t.Helper()
	tables, err := store.KeyTablesNotCounted(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	counted := len(store.KeyCountTables()) - len(gone)
	if len(tables) == 0 {
		return 0, fmt.Sprintf(": %d of %d tables read, \\d+ rows\nkey-fill count: no wrong key in %d tables\n$", counted, counted, counted)
	}
	return 1, fmt.Sprintf(": %d of %d tables read, \\d+ rows\nkey-fill count: the count is not complete: %d tables have key columns, and no part of this program judges them yet: %s\n$",
		counted, counted+len(tables), len(tables), strings.Join(tables, ", "))
}

type keyFillOutput struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (out *keyFillOutput) Write(p []byte) (int, error) {
	out.mu.Lock()
	defer out.mu.Unlock()
	return out.text.Write(p)
}

func (out *keyFillOutput) String() string {
	out.mu.Lock()
	defer out.mu.Unlock()
	return out.text.String()
}

func countedKeys(t *testing.T, database *store.Store, build string) (int, string) {
	t.Helper()
	var out keyFillOutput
	code := keyCounting{clock: clock.Real(), poll: 20 * time.Millisecond, limit: time.Minute, lock: 2 * time.Second, build: build, duty: 1, lasts: true}.run(t.Context(), database.Pool.Config().ConnString(), &out, &out)
	return code, out.String()
}

func TestTheKeyCountRefusesEveryServerButItsOwnBuilds(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if code, out := countedKeys(t, database, "counted0commit"); code != 1 || !strings.Contains(out, "server_processes names no server") {
		t.Errorf("without a server: exit %d with %q, want 1", code, out)
	}
	registerServer(t, database, countedServer, "counted0commit", true)
	endKeyFill(t, database)
	if _, err := database.Pool.Exec(t.Context(), `update key_fills set done_at = null where table_name in ('comments', 'definitions_answer_author')`); err != nil {
		t.Fatal(err)
	}
	if code, out := countedKeys(t, database, "counted0commit"); code != 4 || !strings.Contains(out, "the count is not complete: the key fill of comments has not ended; the key fill of definitions_answer_author has not ended\n") {
		t.Errorf("before two steps have ended: exit %d with %q, want 4, both steps and no count", code, out)
	}
	endKeyFill(t, database)
	wantCode, wantEnd := uncountedKeys(t, database)
	if code, out := countedKeys(t, database, "counted0commit"); code != wantCode || !regexp.MustCompile(wantEnd).MatchString(out) {
		t.Errorf("beside a server of its own build: exit %d with %q, want %d and %q", code, out, wantCode, wantEnd)
	}
	if _, err := database.Pool.Exec(t.Context(), `update key_fill_control set paused = true`); err != nil {
		t.Fatal(err)
	}
	if code, out := countedKeys(t, database, "counted0commit"); code != 4 || !strings.Contains(out, "the count is not complete: the key fill is paused\n") {
		t.Errorf("beside a paused fill: exit %d with %q, want 4 and the pause", code, out)
	}
	endKeyFill(t, database)

	registerServer(t, database, olderServer, "another0commit", true)
	if code, out := countedKeys(t, database, "counted0commit"); code != 4 || !strings.Contains(out, "the server "+olderServer+" runs commit another0commit, and this program is commit counted0commit") || strings.Contains(out, " rows read, ") {
		t.Errorf("beside a server of another build: exit %d with %q, want 4, both commits and no count", code, out)
	}
	if _, err := database.Pool.Exec(t.Context(), `delete from server_process_session_recording where instance = $1`, olderServer); err != nil {
		t.Fatal(err)
	}
	if code, out := countedKeys(t, database, "counted0commit"); code != 4 || !strings.Contains(out, "a server that records no use of agent sessions can write beside the fill: instance "+olderServer+", commit another0commit") || strings.Contains(out, " rows read, ") {
		t.Errorf("beside an older server: exit %d with %q, want 4, the server and no count", code, out)
	}
}

// TestTheKeyCountRepeatsAfterAnotherServer: a server of another release can store a key that this one would not, also where
// it records the use of agent sessions.
func TestTheKeyCountRepeatsAfterAnotherServer(t *testing.T) {
	t.Parallel()
	for _, other := range []struct {
		name    string
		records bool
		says    string
	}{
		{"that records no use of sessions", false, "a server that records no use of agent sessions can write beside the fill: instance " + olderServer + ", commit older0commit"},
		{"of another build", true, "the server " + olderServer + " runs commit older0commit, and this program is commit counted0commit: use the program of the build that every server runs"},
	} {
		t.Run(other.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			registerServer(t, database, countedServer, "counted0commit", true)
			endKeyFill(t, database)
			tables := store.KeyCountTables()
			held := tables[2]
			holder, err := database.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			if _, err := holder.Exec(t.Context(), `lock table `+held+` in access exclusive mode`); err != nil {
				t.Fatal(err)
			}
			var out keyFillOutput
			ended := make(chan int, 1)
			go func() {
				ended <- keyCounting{clock: clock.Real(), poll: 20 * time.Millisecond, limit: time.Minute, lock: 2 * time.Second, build: "counted0commit", duty: 1, lasts: true}.run(t.Context(), database.Pool.Config().ConnString(), &out, &out)
			}()
			says := func(what string) {
				t.Helper()
				testwait.Eventually(t, "the count to say "+what, func() bool { return strings.Contains(out.String(), what) })
			}
			says(tables[1] + ": 0 rows read, ")
			registerServer(t, database, olderServer, "older0commit", other.records)
			if err := holder.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			says("count 1 of at most 3 ends, because " + other.says + ". Every table is counted again once it has gone")
			if text := out.String(); strings.Contains(text, " tables read, ") || strings.Contains(text, held+": 0 rows read, ") {
				t.Errorf("the count goes on beside that server:\n%s", text)
			}
			if _, err := database.Pool.Exec(t.Context(), `with ended as (delete from server_process_session_recording where instance = $1) delete from server_processes where instance = $1`, olderServer); err != nil {
				t.Fatal(err)
			}
			code := testwait.Receive(t, "the end of the count", ended)
			wantCode, wantEnd := uncountedKeys(t, database)
			if text := out.String(); code != wantCode || strings.Count(text, ", "+tables[0]+": ") != 2 || strings.Count(text, ", "+held+": ") != 1 || !regexp.MustCompile(wantEnd).MatchString(text) {
				t.Errorf("after that server has gone: exit %d, want %d with every table counted from the first one on:\n%s", code, wantCode, text)
			}
			registerServer(t, database, olderServer, "older0commit", other.records)
			conn, err := pgx.ConnectConfig(t.Context(), database.Pool.Config().ConnConfig)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(context.Background())
			if err := (keyCounting{clock: clock.Real(), limit: time.Minute, build: "counted0commit"}).requireSameServers(t.Context(), conn); !errors.As(err, new(*store.ServersInTheWay)) || err.Error() != other.says {
				t.Errorf("at its end the count says of that server %v, want %q", err, other.says)
			}
		})
	}
}

// TestTheKeyCountAsksForTheFillAtItsEnd: a step that begins again during the count writes keys into tables already counted.
func TestTheKeyCountAsksForTheFillAtItsEnd(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	registerServer(t, database, countedServer, "counted0commit", true)
	endKeyFill(t, database)
	tables := store.KeyCountTables()
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(t.Context(), `lock table `+tables[1]+` in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	var out keyFillOutput
	ended := make(chan int, 1)
	go func() {
		ended <- keyCounting{clock: clock.Real(), poll: 20 * time.Millisecond, limit: time.Minute, lock: 2 * time.Second, build: "counted0commit", duty: 1, lasts: true}.run(t.Context(), database.Pool.Config().ConnString(), &out, &out)
	}()
	testwait.Eventually(t, "the count to read the first table", func() bool { return strings.Contains(out.String(), tables[0]+": 0 rows read, ") })
	if _, err := database.Pool.Exec(t.Context(), `update key_fills set done_at = null where table_name = 'comments'`); err != nil {
		t.Fatal(err)
	}
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	code := testwait.Receive(t, "the end of the count", ended)
	if text := out.String(); code != 4 || strings.Contains(text, " tables read, ") || !strings.Contains(text, "the count is not complete: the key fill of comments has not ended\n") {
		t.Errorf("with a step that begins again: exit %d, want 4, the step and no sum:\n%s", code, text)
	}
}

func TestTheKeyFillCommandsGiveAHeldLockAsTheReason(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	endKeyFill(t, database)
	registerServer(t, database, countedServer, "counted0commit", true)
	hold := func(statement string) pgx.Tx {
		t.Helper()
		holder, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
		if _, err := holder.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
		return holder
	}
	url := database.Pool.Config().ConnString()

	holder := hold(`select from key_fills for update`)
	var refusal bytes.Buffer
	if code := beginKeyFillAgain(t.Context(), url, "counted0commit", &refusal, &refusal); code != 4 || !strings.Contains(refusal.String(), "nothing begins again: ") || !strings.Contains(refusal.String(), "canceling statement due to lock timeout") {
		t.Errorf("with held steps begin-again exits %d with %q, want 4 and the lock as the reason", code, refusal.String())
	}
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}

	table := store.KeyCountTables()[0]
	holder = hold(`lock table ` + table + ` in access exclusive mode`)
	var out keyFillOutput
	ended := make(chan int, 1)
	go func() {
		ended <- keyCounting{clock: clock.Real(), poll: 20 * time.Millisecond, limit: time.Minute, lock: 2 * time.Second, build: "counted0commit", duty: 1, lasts: true}.run(t.Context(), url, &out, &out)
	}()
	var first time.Time
	testwait.Eventually(t, "the count to ask a second time for the table that is held", func() bool {
		var asked *time.Time
		if err := database.Pool.QueryRow(t.Context(), `select max(query_start) from pg_stat_activity where datname = current_database()
			and application_name = 'envoy-dispatch key-fill count' and `+lockwaittest.WaitingOn("relation")).Scan(&asked); err != nil || asked == nil {
			return false
		}
		if first.IsZero() {
			first = *asked
		}
		return asked.After(first)
	})
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	code := testwait.Receive(t, "the end of the count", ended)
	wantCode, _ := uncountedKeys(t, database)
	if text := out.String(); code != wantCode || !regexp.MustCompile(`, `+table+`: 0 rows read, .*, [1-9]\d* statements cancelled and sent again\n`).MatchString(text) {
		t.Errorf("after a held lock the count exits %d, want %d and the statements that were sent again:\n%s", code, wantCode, text)
	}
}

func TestTheKeyCountCanNeitherWriteNorMissAHiddenRow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	conn, err := connectToCount(t.Context(), database.Pool.Config().ConnString(), keyFillLock)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(t.Context(), `update key_fill_control set duty = 0.5`); !store.ReadSQLState(err).Is("25006") {
		t.Errorf("a write in the count's session gives %v, want the refusal of a read-only transaction", err)
	}
	if _, err := conn.Exec(t.Context(), `set role dispatch_app`); err != nil {
		t.Fatal(err)
	}
	count, err := store.NewKeyCounter(clock.Real(), slog.New(slog.DiscardHandler), 1).Count(t.Context(), conn, "comments")
	if err == nil || !strings.Contains(err.Error(), "comments") || !strings.Contains(err.Error(), "row-level security") {
		t.Errorf("for a login that a policy hides rows from the count is %+v (%v), want a refusal that names the table and the policy", count, err)
	}
}

// TestTheKeyCountEndsWithOneForWhatItCannotRead: nothing leads from a table that the count cannot read, or from a wrong row,
// to an end that says every key is right.
func TestTheKeyCountEndsWithOneForWhatItCannotRead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	registerServer(t, database, countedServer, "counted0commit", true)
	endKeyFill(t, database)
	exec := func(statement string) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	ends := func(when string, wantCode int, says ...string) {
		t.Helper()
		var out keyFillOutput
		code := keyCounting{clock: clock.Real(), poll: 20 * time.Millisecond, limit: time.Minute, lock: 20 * time.Millisecond, build: "counted0commit", duty: 1, lasts: true}.run(t.Context(), database.Pool.Config().ConnString(), &out, &out)
		text := out.String()
		if code != wantCode || strings.Contains(text, "no wrong key") {
			t.Errorf("%s: exit %d, want %d and no word of right keys:\n%s", when, code, wantCode, text)
		}
		for _, part := range says {
			if !strings.Contains(text, part) {
				t.Errorf("%s: the count does not say %q:\n%s", when, part, text)
			}
		}
	}

	exec(`insert into projects (key, name, default_assignee) values ('ONE', 'One', 'carol'), ('TWO', 'Two', 'carol')`)
	exec(`insert into issues (key, project_key, number, title, rank, created_by) values ('ONE-1', 'ONE', 1, 'counted', '00000000000000000001', '{"kind":"user","id":"carol"}')`)
	exec(`insert into comments (issue_key, author, body) values ('ONE-1', '{"kind":"user","id":"carol"}', 'counted')`)
	exec(`alter table comments drop constraint if exists comments_row_security_key_check`)
	exec(`alter table comments disable trigger user`)
	exec(`update comments set project_key = 'TWO'`)
	ends("with a wrong row", 1, "comments: 1 rows read, ", " tables, comment", "comments", ": somebody has to look at them\n")
	exec(`update comments set project_key = 'ONE'`)

	first := store.KeyCountTables()[0]
	exec(`alter table ` + first + ` rename column project_key to project_keys`)
	ends("with a renamed column", 1, "the count is not complete: count the keys of "+first+" after 0 rows: ", "project_key")
	exec(`alter table ` + first + ` rename column project_keys to project_key`)

	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(t.Context(), `lock table `+first+` in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	ends("with a lock that stays", 4, "the count is not complete: ", first, "lock timeout")
}

func TestTheKeyCountReadsTheTablesThatAreNamed(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	registerServer(t, database, countedServer, "counted0commit", true)
	endKeyFill(t, database)
	for _, statement := range []string{
		`update key_fill_control set paused = true`, `update key_fills set done_at = null where table_name = 'asks'`,
		`insert into projects (key, name, default_assignee) values ('ONE', 'One', 'carol')`,
		`insert into issues (key, project_key, number, title, rank, created_by) values ('ONE-1', 'ONE', 1, 'One', 'a', '{"kind":"user","id":"carol"}'), ('ONE-2', 'ONE', 2, 'Two', 'b', '{"kind":"user","id":"carol"}')`,
		`insert into issue_links (issue_key, target_key, kind) values ('ONE-1', 'ONE-2', 'blocked_by')`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	count := func(when string, want int, says string, args ...string) {
		t.Helper()
		var out keyFillOutput
		if code := keyFill(t.Context(), append([]string{"count"}, args...), database.Pool.Config().ConnString(), "counted0commit", &out, &out); code != want || !regexp.MustCompile(says).MatchString(out.String()) {
			t.Errorf("%s: key-fill count %q: exit %d with %q, want %d and %q", when, args, code, out.String(), want, says)
		}
	}
	none := 0
	if !requestsCarryTheirViewer {
		none = keyFillNotLasting
	}
	const only = "^key-fill count: only the named tables are counted now. Count every table once the fill has ended\n"
	count("while the fill is paused before another table", none, only+`key-fill count: table 1 of 2, issue_links: 1 rows read, [^\n]*\nkey-fill count: table 2 of 2, issues: 2 rows read, [^\n]*\nkey-fill count: 2 of 2 tables read, 3 rows\nkey-fill count: no wrong key in 2 tables`, "--duty", "0.5", "issues", "issue_links", "issues")
	count("before the step of one of them", 4, only+"key-fill count: the count is not complete: the key fill of asks has not ended\n$", "issue_links", "asks")
	count("before the end of the fill", 4, "^key-fill count: the count is not complete: the key fill is paused; the key fill of asks has not ended\n$")
	count("with a name that no table has", 2, "^key-fill count: this release judges no keys of a table \"links\"\n$", "issue_links", "links")
	if _, err := database.Pool.Exec(t.Context(), `set session_replication_role = replica; update issue_links set project_key = null; reset session_replication_role`, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatal(err)
	}
	count("beside a wrong key of another table", none, "no wrong key in 1 tables", "issues")
	count("with a wrong key", 1, "wrong or unfinished keys in 1 of 1 tables, issue_links: somebody has to look at them\n$", "issue_links")
}

func TestTheKeyCountPassesOverATableThatIsGone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	registerServer(t, database, countedServer, "counted0commit", true)
	endKeyFill(t, database)
	if _, err := database.Pool.Exec(t.Context(), `drop table issue_links cascade`); err != nil {
		t.Fatal(err)
	}
	wantCode, wantEnd := uncountedKeys(t, database, "issue_links")
	code, out := countedKeys(t, database, "counted0commit")
	if code != wantCode || !regexp.MustCompile(wantEnd).MatchString(out) || !regexp.MustCompile(`table \d+ of \d+, issue_links: passed over, because the database no longer has it\n`).MatchString(out) {
		t.Errorf("without issue_links the count exits %d, want %d, a line that passes over it and %q:\n%s", code, wantCode, wantEnd, out)
	}
	if err := store.RequireKeyTablesGone(t.Context(), database.Pool, []string{"issue_links"}); err != nil {
		t.Errorf("a table that is still gone: %v", err)
	}
	if err := store.RequireKeyTablesGone(t.Context(), database.Pool, []string{"issue_links", "issues"}); err == nil || !strings.Contains(err.Error(), "is there again, and its rows are not counted: issues") {
		t.Errorf("a table that came back after the count had passed over it: %v, want its name", err)
	}
	if _, err := database.Pool.Exec(t.Context(), `update key_fills set done_at = null where table_name = 'issue_links'`); err != nil {
		t.Fatal(err)
	}
	if code, out := countedKeys(t, database, "counted0commit"); code != 4 || !strings.Contains(out, "the key fill of issue_links has not ended") {
		t.Errorf("with a row of key_fills that is open for a table that is gone: exit %d with %q, want 4 and the step", code, out)
	}
}

func TestTheKeyCountSaysWhatRepairsAWrongKey(t *testing.T) {
	t.Parallel()
	right := store.KeyCount{Table: "issues", Rows: 5}
	const notComplete = "key-fill count: the count is not complete: 2 tables have key columns, and no part of this program judges them yet: graph_nodes, graph_tuples\n"
	for _, c := range []struct {
		counts    []store.KeyCount
		uncounted []string
		code      int
		says      string
		lasts     bool
	}{
		{nil, nil, 0, "key-fill count: 1 of 1 tables read, 5 rows\nkey-fill count: no wrong key in 1 tables\n", true},
		{nil, nil, 5, "key-fill count: 1 of 1 tables read, 5 rows\nkey-fill count: no wrong key in 1 tables now, but this count allows nothing: a server of this release can still store an agent's answer to a definition without the agent's project, " +
			"where it cannot record the use of the agent's session in time. Once every server runs a release that closes this gap (requestsCarryTheirViewer in key_fill_count.go), run `envoy-dispatch key-fill begin-again` and count again\n", false},
		{[]store.KeyCount{{Table: "going_events", Unfinished: 2}}, nil, 1, "key-fill count: left unfinished by the fill: 2 in table going_events\nkey-fill count: 2 of 2 tables read, 5 rows\n" +
			"key-fill count: wrong or unfinished keys in 1 of 2 tables, going_events: somebody has to look at them\n", true},
		{[]store.KeyCount{{Table: "comment_deliveries", Behind: 1}, {Table: "comments", Differs: 1}, {Table: "events", Behind: 2}}, nil, 1, "key-fill count: 4 of 4 tables read, 5 rows\n" +
			"key-fill count: a server of an older release wrote behind the fill in comment_deliveries, events: run `envoy-dispatch key-fill begin-again`, and count again once its steps have ended\n" +
			"key-fill count: wrong or unfinished keys in 3 of 4 tables, comment_deliveries, comments, events: somebody has to look at them\n", true},
		{[]store.KeyCount{{Table: "comment_deliveries", Astray: 2, Open: 1, Strict: 4, Follows: 3, Some: []string{"comment_id a, attempt 1", "comment_id b, attempt 1"}}, {Table: "events", Strict: 1, Follows: 1}}, nil, 1,
			"key-fill count: in another project, or with another owner or reader, than the row that it was made from: 2 in table comment_deliveries\n" +
				"key-fill count: without a second project or owner of the row that it was made from, so more people read it: 1 in table comment_deliveries\n" +
				"key-fill count: with a second project too many, or without a reader of the row that it was made from, so fewer people read it, and that is not wrong: 4 in table comment_deliveries\n" +
				"key-fill count: made from an older version of a file in an agent's conversation, and in the project that the file had then, which is right: 3 in table comment_deliveries\n" +
				"key-fill count: some of those rows of comment_deliveries that are wrong: comment_id a, attempt 1; comment_id b, attempt 1\n" +
				"key-fill count: with a second project too many, or without a reader of the row that it was made from, so fewer people read it, and that is not wrong: 1 in table events\n" +
				"key-fill count: made from an older version of a file in an agent's conversation, and in the project that the file had then, which is right: 1 in table events\n" +
				"key-fill count: 3 of 3 tables read, 5 rows\nkey-fill count: wrong or unfinished keys in 1 of 3 tables, comment_deliveries: somebody has to look at them\n", true},
		{[]store.KeyCount{{Table: "events", Expected: 1000000}, {Table: "messages", Rows: 499, Expected: 1000}, {Table: "asks", Rows: 500, Expected: 1000}, {Table: "comments", Rows: 2002, Expected: 1000}}, nil, 1, "key-fill count: 5 of 5 tables read, 3006 rows\n" +
			"key-fill count: the count is not complete: it read less than half of the rows that PostgreSQL expects in events, messages. Either it has missed rows, or the estimate is old: count again once PostgreSQL has analyzed them\n", true},
		{[]store.KeyCount{{Table: "messages", Unjudged: 7}}, nil, 0, "key-fill count: nobody knows who wrote it, so it stands in no project: 7 in table messages\n" +
			"key-fill count: 2 of 2 tables read, 5 rows\nkey-fill count: no wrong key in 2 tables\n", true},
		{[]store.KeyCount{{Table: "comments", Elsewhere: 1}, {Table: "messages", Differs: 1}}, nil, 1, "key-fill count: 3 of 3 tables read, 5 rows\n" +
			"key-fill count: wrong or unfinished keys in 2 of 3 tables, comments, messages: somebody has to look at them\n", true},
		{nil, []string{"graph_nodes", "graph_tuples"}, 1, "key-fill count: 1 of 3 tables read, 5 rows\n" + notComplete, true},
		{[]store.KeyCount{{Table: "comments", Differs: 1}}, []string{"graph_nodes", "graph_tuples"}, 1, "key-fill count: 2 of 4 tables read, 5 rows\n" +
			"key-fill count: wrong or unfinished keys in 1 of 2 tables, comments: somebody has to look at them\n" + notComplete, true},
	} {
		var out bytes.Buffer
		if code := reportKeyCounts(append([]store.KeyCount{right}, c.counts...), c.uncounted, c.lasts, &out); code != c.code || out.String() != c.says {
			t.Errorf("%v without %v: exit %d with %q, want %d and %q", c.counts, c.uncounted, code, out.String(), c.code, c.says)
		}
	}
	for rows, want := range map[int64]string{400: "WARNING: PostgreSQL expects about 1000", 600: "PostgreSQL expects about 1000", 2002: "PostgreSQL expects about 1000"} {
		if got := expectedRows(store.KeyCount{Rows: rows, Expected: 1000}); !strings.HasPrefix(got, want) {
			t.Errorf("%d rows of a table with an estimate of 1000: %q, want %q", rows, got, want)
		}
	}
}

// In the repository agent-infra, legion/key-count.sh runs these words as a Job and takes a count for whole only by this line, so
// a word or a line that changes here alone makes that Job refuse the release.
func TestTheJobOfTheKeyCountFindsItsWordsAndItsLine(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"begin-again"},
		{"clear-stop", "--stop", "the reason", "--repair", "what was repaired"},
		{"count"},
		{"count", "--duty", "0.25"},
	} {
		var out bytes.Buffer
		if code := keyFill(t.Context(), args, "postgres://127.0.0.1:1/nowhere", "counted0commit", &out, &out); code == 0 || code == 2 {
			t.Errorf("key-fill %q without a database: exit %d with %q, want the failure to connect, since 2 says that the word is not known", args, code, out.String())
		}
		if word := "envoy-dispatch key-fill " + args[0]; !strings.Contains(keyFillUsage, word) {
			t.Errorf("the usage does not name %q, by which the Job knows what a release can do: %s", word, keyFillUsage)
		}
	}
	var out bytes.Buffer
	reportKeyCounts([]store.KeyCount{{Table: "comments", Rows: 5}, {Table: "issues"}}, nil, true, &out)
	whole := regexp.MustCompile(`(^|\n)key-fill count: ([1-9][0-9]*) of ([0-9]+) tables read, ([0-9]+) rows(\n|$)`)
	if got := whole.FindStringSubmatch(out.String()); got == nil || got[2] != "2" || got[3] != "2" || got[4] != "5" {
		t.Errorf("a count of 2 tables with 5 rows says %q, want 2, 2 and 5 where %s looks for them", out.String(), whole)
	}
}

// TestTheKeyCountKnowsWhetherARequestCarriesItsViewer compares requestsCarryTheirViewer with a write of the built server.
// TestTheKeyCountKnowsWhetherAnAgentsAnswerCarriesItsViewer: an agent's answer to a definition is what a server can store
// without the agent's project after the count, so the constant follows that write and no other.
func TestTheKeyCountKnowsWhetherAnAgentsAnswerCarriesItsViewer(t *testing.T) {
	t.Parallel()
	const definition = "9e000000-0000-4000-8000-000000000009"
	database := storetest.Open(t)
	process := startDispatchProcess(t, database.Pool.Config().ConnString())
	process.waitHealthy(t)
	process.call(t, http.MethodPost, "/api/v1/projects", `{"key":"VIEWED","name":"Viewed"}`, http.StatusCreated)
	process.call(t, http.MethodPost, "/api/v1/issues", `{"project":"VIEWED","title":"Who writes this","spec":"A spec.","force":true}`, http.StatusCreated)
	for _, statement := range []string{
		`create table viewer_of_the_write (open text not null)`,
		`create function note_the_viewer() returns trigger language plpgsql security definer as $$ begin
			insert into public.viewer_of_the_write values (coalesce(current_setting('dispatch.viewer_open', true), '')); return new; end $$`,
		`insert into definitions (id, person, artifact_id, words, writer, agent_question) select '` + definition + `', 'alice', id, '{spec}', 'asked-agent', 'What is a spec?' from artifacts limit 1`,
		`create trigger note_the_viewer before update of agent_answer on definitions for each row execute function note_the_viewer()`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	answer := process.send(t, http.MethodPost, "/api/v1/messages/"+definition+"/reply", `{"attempt":1,"body":"A text that says what to build.","actor":{"kind":"session","id":"asked-agent"}}`, http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}})
	if answer.status != http.StatusAccepted {
		t.Fatalf("the agent's answer: %d %s, want it kept", answer.status, answer.body)
	}
	var open string
	if err := database.Pool.QueryRow(t.Context(), `select open from viewer_of_the_write`).Scan(&open); err != nil {
		t.Fatal(err)
	}
	if carries := open != ""; carries != requestsCarryTheirViewer {
		t.Errorf("set requestsCarryTheirViewer in packages/envoy/cmd/dispatch/key_fill_count.go to %t, which is the whole change: an agent's answer writes with its viewer: %t", carries, carries)
	}
}

func TestTheKeyFillCommandBeginsAgainOnlyBesideItsOwnBuild(t *testing.T) {
	t.Parallel()
	const build = "counted0commit"
	database := storetest.Open(t)
	endKeyFill(t, database)
	left := func() (left int) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from key_fills where done_at is null`).Scan(&left); err != nil {
			t.Fatal(err)
		}
		return left
	}
	run := func(want int, says string, args ...string) {
		t.Helper()
		var out bytes.Buffer
		if code := keyFill(t.Context(), args, database.Pool.Config().ConnString(), build, &out, &out); code != want || !strings.Contains(out.String(), says) {
			t.Errorf("key-fill %q: exit %d with %q, want %d and %q", args, code, out.String(), want, says)
		}
	}
	for _, args := range [][]string{{"begin-again", "now"}, {"count", "--duty", "0"}, {"count", "--duty", "1.5"}, {"count", "--stop", "a stop"}} {
		run(2, keyFillUsage, args...)
	}
	registerServer(t, database, countedServer, "another0commit", true)
	run(4, "nothing begins again: the server "+countedServer+" runs commit another0commit", "begin-again")
	if got := left(); got != 0 {
		t.Errorf("a refused command leaves %d steps to walk, want none", got)
	}
	if _, err := database.Pool.Exec(t.Context(), `update server_processes set commit = $1`, build); err != nil {
		t.Fatal(err)
	}
	pass, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer pass.Release()
	lease := func(statement string) {
		t.Helper()
		var done bool
		if err := pass.QueryRow(t.Context(), statement, advisorystore.LeaseNamespace, store.KeyFillLease).Scan(&done); err != nil || !done {
			t.Fatalf("%s: %t, %v", statement, done, err)
		}
	}
	lease(`select pg_try_advisory_lock($1, hashtext($2))`)
	run(4, "nothing begins again: a server makes a pass of the key fill, which holds the lease key-fill", "begin-again")
	if got := left(); got != 0 {
		t.Errorf("beside a pass of the fill %d steps begin again, want none", got)
	}
	lease(`select pg_advisory_unlock($1, hashtext($2))`)
	run(0, "steps begin again: ", "begin-again")
	if got := left(); got == 0 {
		t.Error("the command begins no step again")
	}
	if held, err := duty.LeaseHeld(t.Context(), database.Pool, store.KeyFillLease); err != nil || held {
		t.Errorf("after the command the lease of the key fill is held: %t (%v), want it free for the next pass", held, err)
	}
}
