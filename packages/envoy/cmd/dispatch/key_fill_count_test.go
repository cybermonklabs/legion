package main

import (
	"bytes"
	"context"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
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
	if _, err := database.Pool.Exec(t.Context(), `update key_fills set started_at = now(), done_at = now()`); err != nil {
		t.Fatal(err)
	}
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
	code := keyCounting{clock: clock.Real(), poll: 20 * time.Millisecond, limit: time.Minute, build: build, duty: 1}.run(t.Context(), database.Pool.Config().ConnString(), &out, &out)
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
	if code, out := countedKeys(t, database, "counted0commit"); code != 4 || !strings.Contains(out, "2 steps of the key fill have not ended: definitions_answer_author, comments") && !strings.Contains(out, "2 steps of the key fill have not ended: comments, definitions_answer_author") || strings.Contains(out, " rows read, ") {
		t.Errorf("before two steps have ended: exit %d with %q, want 4, both steps and no count", code, out)
	}
	endKeyFill(t, database)
	if code, out := countedKeys(t, database, "counted0commit"); code != 0 || !regexp.MustCompile(`: ([1-9]\d\d) of ([1-9]\d\d) tables read, \d+ rows\nkey-fill count: no wrong key in [1-9]\d\d tables\n$`).MatchString(out) || !strings.Contains(out, ", comments: 0 rows read, PostgreSQL has no estimate, ") {
		t.Errorf("beside a server of its own build: exit %d with %q, want 0 and every table counted", code, out)
	}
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

func TestTheKeyCountRepeatsAfterAnOlderServer(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	registerServer(t, database, countedServer, "counted0commit", true)
	endKeyFill(t, database)
	tables := store.KeyCountTables()
	last := tables[len(tables)-1]
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(t.Context(), `lock table `+last+` in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	var out keyFillOutput
	ended := make(chan int, 1)
	go func() {
		ended <- keyCounting{clock: clock.Real(), poll: 20 * time.Millisecond, limit: time.Minute, build: "counted0commit", duty: 1}.run(t.Context(), database.Pool.Config().ConnString(), &out, &out)
	}()
	says := func(what string) {
		t.Helper()
		testwait.Eventually(t, "the count to say "+what, func() bool { return strings.Contains(out.String(), what) })
	}
	says(tables[len(tables)-2] + ": 0 rows read, ")
	registerServer(t, database, olderServer, "older0commit", false)
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	says("at the end of count 1 a server that records no use of agent sessions can write beside the fill: instance " + olderServer + ", commit older0commit. Every table is counted again once it has gone")
	if text := out.String(); strings.Contains(text, "no wrong key") {
		t.Errorf("the count ends beside an older server:\n%s", text)
	}
	if _, err := database.Pool.Exec(t.Context(), `delete from server_processes where instance = $1`, olderServer); err != nil {
		t.Fatal(err)
	}
	code := testwait.Receive(t, "the end of the count", ended)
	if text := out.String(); code != 0 || strings.Count(text, ", "+tables[0]+": ") != 2 || !strings.Contains(text, "no wrong key in ") {
		t.Errorf("after the older server has gone: exit %d, want 0 with every table counted twice:\n%s", code, text)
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
		ended <- keyCounting{clock: clock.Real(), poll: 20 * time.Millisecond, limit: time.Minute, build: "counted0commit", duty: 1}.run(t.Context(), url, &out, &out)
	}()
	var first time.Time
	testwait.Eventually(t, "the count to ask a second time for the table that is held", func() bool {
		var asked *time.Time
		if err := database.Pool.QueryRow(t.Context(), `select max(query_start) from pg_stat_activity where datname = current_database()
			and application_name = 'envoy-dispatch key-fill count' and wait_event_type = 'Lock'`).Scan(&asked); err != nil || asked == nil {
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
	if text := out.String(); code != 0 || !regexp.MustCompile(`, `+table+`: 0 rows read, .*, [1-9]\d* statements cancelled and sent again\n`).MatchString(text) {
		t.Errorf("after a held lock the count exits %d, want 0 and the statements that were sent again:\n%s", code, text)
	}
}

func TestTheKeyCountCannotWrite(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	conn, err := connectToCount(t.Context(), database.Pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(t.Context(), `update key_fill_control set duty = 0.5`); !store.ReadSQLState(err).Is("25006") {
		t.Errorf("a write in the count's session gives %v, want the refusal of a read-only transaction", err)
	}
}

func TestTheKeyCountSaysWhatRepairsAWrongKey(t *testing.T) {
	t.Parallel()
	right := store.KeyCount{Table: "issues", Relations: 1, Rows: 5}
	for _, c := range []struct {
		wrong []store.KeyCount
		code  int
		says  string
	}{
		{nil, 0, "1 of 1 tables read, 5 rows\nkey-fill count: no wrong key in 1 tables"},
		{[]store.KeyCount{{Table: "going_events", Unfinished: 2}}, 1, "left unfinished by the fill: 2 in table going_events\nkey-fill count: 2 of 2 tables read, 5 rows\nkey-fill count: no wrong key in 2 tables"},
		{[]store.KeyCount{{Table: "definitions", Unfinished: 2, Differs: 1}}, 1, "left unfinished by the fill: 2 in table definitions\nkey-fill count: 2 of 2 tables read, 5 rows\nkey-fill count: wrong keys in 1 of 2 tables, definitions: somebody has to look at them"},
		{[]store.KeyCount{{Table: "comment_deliveries", Behind: 1}, {Table: "comments", Differs: 1}, {Table: "events", Behind: 2}}, 1, "a server of an older release wrote behind the fill in comment_deliveries, events: run `envoy-dispatch key-fill begin-again`, " +
			"and count again once its steps have ended\nkey-fill count: wrong keys in 3 of 4 tables, comment_deliveries, comments, events: somebody has to look at them"},
		{[]store.KeyCount{{Table: "comment_deliveries", Differs: 1}, {Table: "comments", Unjudged: 1}}, 1, "wrong keys in 2 of 3 tables, comment_deliveries, comments: somebody has to look at them"},
	} {
		var out bytes.Buffer
		for index := range c.wrong {
			c.wrong[index].Relations = 1
		}
		if code := reportKeyCounts(append([]store.KeyCount{right}, c.wrong...), 1+len(c.wrong), &out); code != c.code || !strings.Contains(out.String(), c.says) {
			t.Errorf("%v: exit %d with %q, want %d and %q", c.wrong, code, out.String(), c.code, c.says)
		}
	}
}

// TestTheKeyCountIsNotCompleteWithoutEachTable: a count that has read nothing of a table finds no wrong key in it.
func TestTheKeyCountIsNotCompleteWithoutEachTable(t *testing.T) {
	t.Parallel()
	read := store.KeyCount{Table: "issues", Relations: 1, Rows: 5}
	for name, counts := range map[string][]store.KeyCount{
		"a table that the count left out":        {read, read},
		"a table of which it opened no relation": {read, read, {Table: "comments"}},
	} {
		var out bytes.Buffer
		if code := reportKeyCounts(counts, 3, &out); code != 1 || !strings.HasSuffix(out.String(), "key-fill count: 2 of 3 tables read, 10 rows\nkey-fill count: the count is not complete: 1 tables were never opened\n") {
			t.Errorf("%s: exit %d with %q, want 1, both numbers and no word of a clean count", name, code, out.String())
		}
	}
	for rows, want := range map[int64]string{400: "WARNING: PostgreSQL expects about 1000", 600: "PostgreSQL expects about 1000", 2002: "WARNING: "} {
		if got := expectedRows(store.KeyCount{Rows: rows, Expected: 1000}); !strings.HasPrefix(got, want) {
			t.Errorf("%d rows of a table with an estimate of 1000: %q, want %q", rows, got, want)
		}
	}
}

func TestTheKeyFillCommandBeginsAgainOnlyBesideItsOwnBuild(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	endKeyFill(t, database)
	left := func() (left int) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from key_fills where done_at is null`).Scan(&left); err != nil {
			t.Fatal(err)
		}
		return left
	}
	env := envGetter(map[string]string{"DATABASE_URL": database.Pool.Config().ConnString()})
	run := func(want int, says string, args ...string) {
		t.Helper()
		var out bytes.Buffer
		if code := runSubcommand(t.Context(), append([]string{"key-fill"}, args...), env, &out, &out); code != want || !strings.Contains(out.String(), says) {
			t.Errorf("key-fill %q: exit %d with %q, want %d and %q", args, code, out.String(), want, says)
		}
	}
	for _, args := range [][]string{{"begin-again", "now"}, {"count", "comments"}, {"count", "--duty", "0"}, {"count", "--duty", "1.5"}, {"count", "--stop", "a stop"}} {
		run(2, keyFillUsage, args...)
	}
	registerServer(t, database, countedServer, "another0commit", true)
	run(4, "nothing begins again: the server "+countedServer+" runs commit another0commit", "begin-again")
	if got := left(); got != 0 {
		t.Errorf("a refused command leaves %d steps to walk, want none", got)
	}
	if _, err := database.Pool.Exec(t.Context(), `update server_processes set commit = $1`, buildCommit); err != nil {
		t.Fatal(err)
	}
	run(0, "steps begin again: ", "begin-again")
	if got := left(); got == 0 {
		t.Error("the command begins no step again")
	}
}
