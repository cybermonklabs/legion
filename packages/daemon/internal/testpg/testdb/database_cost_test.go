package testdb

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/testdbcost"
)

// spanLines is every line the recorder of a test binary wrote under dir (testdbcost's files,
// <exec row>-<pid>.jsonl), each as its JSON object.
func spanLines(t *testing.T, dir string) []map[string]any {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if err != nil {
		t.Fatalf("list the span files: %v", err)
	}
	var lines []map[string]any
	for _, file := range files {
		f, err := os.Open(file)
		if err != nil {
			t.Fatalf("open %s: %v", file, err)
		}
		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 0, 1<<16), 1<<20)
		for scanner.Scan() {
			var line map[string]any
			if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
				t.Fatalf("%s holds a line that is no JSON object (%v): %s", file, err, scanner.Bytes())
			}
			lines = append(lines, line)
		}
		err = scanner.Err()
		f.Close()
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
	}
	return lines
}

// spanOf is the first of lines of kind and key whose db attribute is db, with its attributes.
func spanOf(lines []map[string]any, kind, key, db string) (line, attrs map[string]any, found bool) {
	for _, line := range lines {
		attrs, _ := line["attrs"].(map[string]any)
		if line["kind"] == kind && line["key"] == key && attrs["db"] == db {
			return line, attrs, true
		}
	}
	return nil, nil, false
}

// databaseOf is the database databaseURL names.
func databaseOf(t testing.TB, databaseURL string) string {
	t.Helper()
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatal("a database URL of the package does not parse")
	}
	return config.ConnConfig.Database
}

// Each helper of the package records the span of each database it makes and drops
// (packages/envoy/testdbcost), as database-cost.md's reader reads them: Database's create from
// template1 and, in its test's cleanup, its drop; a Template's create of its template, with the
// migrate callback's own migrate span inside it; a Clone's create
// from the template; the clone's drop once its test returned, marked background; and Main's drop
// of the template. The spans of a test's own database name the test; those of a template, and the
// background drop of a clone, which no test waits for, name none. Each drop names how many forced
// drops it sent.
func TestTheHelpersRecordASpanForEachDatabaseTheyMakeAndDrop(t *testing.T) {
	// Not parallel: testdbcost.Divert moves the process's span lines into this test's directory with
	// t.Setenv, and copies them into the binary's record at the test's end.
	if os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Skip(SkipMessage)
	}
	dir := testdbcost.Divert(t)
	var own string
	t.Run("Database", func(t *testing.T) {
		own = databaseOf(t, Database(t, "legion_testdb_spans"))
	})
	const waited = 200 * time.Millisecond
	var fixture Template
	var template, clone string
	code := fixture.Main("legion_testdb_spans", func(_ context.Context, dsn string) error {
		template = databaseOf(t, dsn)
		time.Sleep(waited)
		return nil
	}, func() int {
		t.Run("Clone", func(t *testing.T) {
			clone = databaseOf(t, fixture.Clone(t, "legion_testdb_spans_clone"))
		})
		return 0
	})
	if code != 0 {
		t.Fatalf("the template's Main returned %d, want 0", code)
	}
	lines := spanLines(t, dir)
	for _, want := range []struct {
		kind, key, db, test string
		attrs               map[string]any
	}{
		{"create", "testdb.Database", own, t.Name() + "/Database", map[string]any{"database": "test", "from": "empty"}},
		{"drop", "testdb.Database", own, t.Name() + "/Database", map[string]any{"database": "test"}},
		{"create", "testdb.Template", template, "", map[string]any{"database": "template", "from": "empty"}},
		{"migrate", "testdb.Template", template, "", nil},
		{"create", "testdb.Template", clone, t.Name() + "/Clone", map[string]any{"database": "test", "from": "template"}},
		{"drop", "testdb.Template", clone, "", map[string]any{"database": "test", "background": true}},
		{"drop", "testdb.Template", template, "", map[string]any{"database": "template"}},
	} {
		line, attrs, ok := spanOf(lines, want.kind, want.key, want.db)
		if !ok {
			t.Errorf("no %s span of key %s for %s among the %d lines written", want.kind, want.key, want.db, len(lines))
			continue
		}
		if line["test"] != want.test || line["error"] != false {
			t.Errorf("%s span of %s for %s: test %v, error %v; want test %q and no error", want.kind, want.key, want.db, line["test"], line["error"], want.test)
		}
		for name, value := range want.attrs {
			if attrs[name] != value {
				t.Errorf("%s span of %s for %s: %s = %v, want %v", want.kind, want.key, want.db, name, attrs[name], value)
			}
		}
		if want.kind == "create" || want.kind == "drop" {
			requireStatementOutcome(t, line, want.kind, true)
		}
		if attempts, _ := attrs["attempts"].(float64); want.kind == "drop" && attempts < 1 {
			t.Errorf("the drop span of %s for %s names %v attempts, want the forced drops it sent", want.key, want.db, attrs["attempts"])
		}
	}
	if line, _, ok := spanOf(lines, "migrate", "testdb.Template", template); ok {
		if seconds, _ := line["seconds"].(float64); seconds < waited.Seconds() {
			t.Errorf("the template's migrate span took %gs, less than the %s its callback waited", seconds, waited)
		}
	}
}

func requireStatementOutcome(t *testing.T, line map[string]any, kind string, success bool) []map[string]any {
	t.Helper()
	attrs, _ := line["attrs"].(map[string]any)
	raw, ok := attrs["statements"].([]any)
	if !ok || len(raw) == 0 {
		t.Fatalf("%s span has no statement array: %v", kind, line)
	}
	if attrs["statement"] != "ran" {
		t.Errorf("statement = %v, want ran", attrs["statement"])
	}
	outcome := "created"
	if kind == "drop" {
		outcome = "dropped"
	}
	entries := make([]map[string]any, len(raw))
	for i, item := range raw {
		entry, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("statement %d is not an object: %v", i, item)
		}
		entries[i] = entry
		start, hasStart := entry["stmt_start"].(float64)
		seconds, hasSeconds := entry["stmt_seconds"].(float64)
		begin, _ := line["start"].(float64)
		duration, _ := line["seconds"].(float64)
		if !hasStart || !hasSeconds || seconds < 0 || start < begin-0.000002 || start+seconds > begin+duration+0.000002 {
			t.Errorf("statement interval is outside its helper: %v", line)
		}
		if i == len(raw)-1 {
			if entry[outcome] != success {
				t.Errorf("%s = %v, want %t", outcome, entry[outcome], success)
			}
			if success {
				for _, key := range []string{"sqlstate", "pg_file", "pg_line", "pg_routine"} {
					if _, exists := entry[key]; exists {
						t.Errorf("successful statement retained %s: %v", key, entry)
					}
				}
			}
		}
	}
	for _, key := range []string{"created", "dropped", "sqlstate", "pg_file", "pg_line", "pg_routine", "stmt_start", "stmt_seconds"} {
		if _, exists := attrs[key]; exists {
			t.Errorf("%s is duplicated on the helper envelope", key)
		}
	}
	return entries
}

func TestCreateRecordsNoStatementWhenItsAdminConnectFails(t *testing.T) {
	// Not parallel: testdbcost.Divert changes the process environment.
	dir := testdbcost.Divert(t)
	_, drop, err := create(t, "postgres://127.0.0.1:1/postgres?sslmode=disable&connect_timeout=1", "legion_no_statement")
	if err == nil || drop != nil {
		t.Fatalf("dead-port create returned error %v and cleanup present %t", err, drop != nil)
	}
	lines := spanLines(t, dir)
	if len(lines) != 1 {
		t.Fatalf("got %d spans, want one failed-connect create", len(lines))
	}
	line := lines[0]
	attrs, _ := line["attrs"].(map[string]any)
	entries, array := attrs["statements"].([]any)
	if line["kind"] != "create" || line["error"] != true || attrs["statement"] != "not run" || !array || len(entries) != 0 {
		t.Errorf("admin connect failure is not an empty not-run create: %v", line)
	}
	for _, key := range []string{"created", "dropped", "sqlstate", "pg_file", "pg_line", "pg_routine", "stmt_start", "stmt_seconds"} {
		if _, exists := attrs[key]; exists {
			t.Errorf("admin connect failure established %s: %v", key, line)
		}
	}
}

// countingListener is a loopback server that accepts each connection and closes it at once,
// counting them: a reading of it connects and fails at once, unread, and accepted is every
// connection the readings of it opened. Its URL disables TLS, so pgx makes one attempt.
func countingListener(t *testing.T) (dsn string, accepted func() int64) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var count atomic.Int64
	var served sync.WaitGroup
	t.Cleanup(func() {
		listener.Close()
		served.Wait()
	})
	served.Go(func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			count.Add(1)
			conn.Close()
		}
	})
	return "postgres://reader@" + listener.Addr().String() + "/postgres?sslmode=disable", count.Load
}

// M3i: a server reading opens no connection to the server and answers no label where nothing
// records (testdbcost.Recording), and opens one where the recorder is on, which records the
// reading, unread. The server is countingListener's. The recorder is on through a
// DATABASE_COST_DIR of the test's own, never testdbcost.Divert, whose end would copy this reading,
// of a server that never named itself, into the binary's record. Planted defect: ServerReading
// without its Recording guard opens one connection with the recorder off.
func TestServerReadingDoesNotConnectWhenNotRecording(t *testing.T) {
	// Not parallel: t.Setenv.
	dsn, accepted := countingListener(t)
	t.Run("recorder off", func(t *testing.T) {
		t.Setenv("DATABASE_COST_DIR", "")
		t.Setenv("RUNNER_TEMP", "")
		before := accepted()
		server := ServerReading(t, dsn, "before")
		if got := accepted() - before; server != "" || got != 0 {
			t.Errorf("with nothing recording, the reading answered %q and opened %d connection(s) to the server, want \"\" and none", server, got)
		}
	})
	t.Run("recorder on", func(t *testing.T) {
		dir := t.TempDir()
		t.Setenv("DATABASE_COST_DIR", dir)
		before := accepted()
		beforeRead := testdbcost.UnixSeconds(time.Now())
		server := ServerReading(t, dsn, "before")
		afterRead := testdbcost.UnixSeconds(time.Now())
		if got := accepted() - before; server != "own:unread" || got != 1 {
			t.Errorf("with the recorder on, the reading answered %q and opened %d connection(s) to the server, want own:unread and one", server, got)
		}
		lines := spanLines(t, dir)
		if len(lines) != 1 || lines[0]["kind"] != "server_reading" || lines[0]["error"] != true {
			t.Fatalf("with the recorder on, the reading recorded %v, want one server_reading line that failed", lines)
		}
		attrs, _ := lines[0]["attrs"].(map[string]any)
		read, _ := attrs["reading"].(map[string]any)
		start, startOK := read["read_start"].(float64)
		end, endOK := read["read_end"].(float64)
		if !startOK || !endOK || !(beforeRead <= start && start <= end && end <= afterRead) {
			t.Errorf("reading interval [%v, %v] does not lie inside the actual call [%v, %v]: %v", start, end, beforeRead, afterRead, read)
		}
	})
}

// statementOutcomeAdmin exercises the real retrying helper without server timing or a
// backend race. Its two distinct refusals precede success; each Exec advances the virtual clock.
type statementOutcomeAdmin struct {
	refusals [2]*pgconn.PgError
	starts   []time.Time
}

func (a *statementOutcomeAdmin) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	a.starts = append(a.starts, time.Now())
	attempt := len(a.starts)
	time.Sleep(time.Duration(attempt) * time.Millisecond)
	if attempt <= len(a.refusals) {
		return pgconn.CommandTag{}, a.refusals[attempt-1]
	}
	return pgconn.CommandTag{}, nil
}

func (a *statementOutcomeAdmin) QueryRow(context.Context, string, ...any) pgx.Row {
	return heldDropRow{}
}

func TestDropRecordsTwoRefusalsAndSuccessInOneHelperSpan(t *testing.T) {
	// Not parallel: testdbcost.Divert changes the process environment.
	synctest.Test(t, func(t *testing.T) {
		dir := testdbcost.Divert(t)
		admin := &statementOutcomeAdmin{refusals: [2]*pgconn.PgError{
			{Code: objectInUse, File: "outcome_fixture.c", Line: 17, Routine: "first_refusal"},
			{Code: objectInUse, File: "outcome_fixture.c", Line: 29, Routine: "second_refusal"},
		}}
		if err := Drop(context.Background(), admin, "legion_statement_outcomes"); err != nil {
			t.Fatal(err)
		}
		lines := spanLines(t, dir)
		if len(lines) != 1 || len(admin.starts) != 3 {
			t.Fatalf("got %d spans and %d attempts, want one span and three attempts", len(lines), len(admin.starts))
		}
		entries := requireStatementOutcome(t, lines[0], "drop", true)
		if len(entries) != 3 {
			t.Fatalf("got %d entries, want both refusals and success", len(entries))
		}
		if lines[0]["error"] != false {
			t.Errorf("successful retry helper has error %v", lines[0]["error"])
		}
		for i, entry := range entries {
			if entry["dropped"] != (i == 2) {
				t.Errorf("attempt %d outcome = %v", i, entry)
			}
			start, _ := entry["stmt_start"].(float64)
			seconds, _ := entry["stmt_seconds"].(float64)
			wantStart := float64(admin.starts[i].UnixMicro()) / 1e6
			if start < wantStart-0.000002 || start > wantStart+0.000002 || seconds != (time.Duration(i+1)*time.Millisecond).Seconds() {
				t.Errorf("attempt %d lost its own interval: %v, want start %.6f and %dms", i, entry, wantStart, i+1)
			}
			if i < 2 {
				pg := admin.refusals[i]
				if entry["sqlstate"] != pg.Code || entry["pg_file"] != pg.File || entry["pg_line"] != float64(pg.Line) || entry["pg_routine"] != pg.Routine {
					t.Errorf("attempt %d lost its typed refusal fields: %v", i, entry)
				}
			}
		}
	})
}

func TestTemplateCreateStaysSuccessfulWhenItsMigrationFails(t *testing.T) {
	// Not parallel: testdbcost.Divert changes the process environment.
	dsn := os.Getenv("LEGION_TEST_PG_DSN")
	if dsn == "" {
		t.Skip(SkipMessage)
	}
	dir := testdbcost.Divert(t)
	failed := errors.New("fixture migration failed")
	var fixture Template
	fixture.prefix = "legion_statement_template"
	fixture.migrate = func(context.Context, string) error { return failed }
	err := fixture.prepare(dsn)
	if fixture.admin != nil {
		t.Cleanup(func() {
			defer fixture.admin.Close()
			if fixture.template != "" {
				if err := Drop(context.Background(), fixture.admin, fixture.template); err != nil {
					t.Error(err)
				}
			}
		})
	}
	if !errors.Is(err, failed) {
		t.Fatalf("prepare returned %v, want the callback failure", err)
	}
	line, _, found := spanOf(spanLines(t, dir), "create", "testdb.Template", fixture.template)
	if !found {
		t.Fatal("failed template helper wrote no create span")
	}
	if line["error"] != true {
		t.Errorf("failed template helper has error %v", line["error"])
	}
	requireStatementOutcome(t, line, "create", true)
}

// statementFatalTB captures the helper's Fatal without failing the containing test.
// Goexit still runs the helper's defers, just as testing.T.Fatal does.
type statementFatalTB struct {
	testing.TB
	failed chan string
}

func (tb statementFatalTB) Fatal(args ...any) { tb.failed <- fmt.Sprint(args...); runtime.Goexit() }
func (tb statementFatalTB) Fatalf(format string, args ...any) {
	tb.failed <- fmt.Sprintf(format, args...)
	runtime.Goexit()
}

func TestTemplateCloneRecordsTheMissingTemplateStatementOutcome(t *testing.T) {
	// Not parallel: testdbcost.Divert changes the process environment.
	dsn := os.Getenv("LEGION_TEST_PG_DSN")
	if dsn == "" {
		t.Skip(SkipMessage)
	}
	dir := testdbcost.Divert(t)
	var fixture Template
	code := fixture.Main("legion_statement_missing", func(context.Context, string) error { return nil }, func() int {
		// Establish the real source through the same once-only preparation Clone uses.
		fixture.once.Do(func() { fixture.err = fixture.prepare(dsn) })
		if fixture.err != nil {
			t.Error(fixture.err)
			return 1
		}
		original := fixture.template
		defer func() { fixture.template = original }()
		missing, err := RandomName("legion_absent_template")
		if err != nil {
			t.Error(err)
			return 1
		}
		fixture.template = missing
		t.Run("missing template", func(t *testing.T) {
			failed := make(chan string, 1)
			done := make(chan struct{})
			go func() {
				defer close(done)
				fixture.Clone(statementFatalTB{TB: t, failed: failed}, "legion_statement_clone")
			}()
			<-done
			select {
			case <-failed:
			default:
				t.Error("Clone returned without refusing the missing template")
			}
		})
		return 0
	})
	if code != 0 {
		t.Fatalf("template lifecycle returned %d, want successful teardown", code)
	}
	found := 0
	for _, line := range spanLines(t, dir) {
		if line["kind"] != "create" || line["key"] != "testdb.Template" || line["test"] != t.Name()+"/missing_template" {
			continue
		}
		found++
		if line["error"] != true {
			t.Errorf("missing-template helper has error %v", line["error"])
		}
		entries := requireStatementOutcome(t, line, "create", false)
		if len(entries) != 1 || entries[0]["sqlstate"] != "3D000" {
			t.Errorf("missing-template outcome = %v, want one 3D000 refusal", entries)
		}
	}
	if found != 1 {
		t.Errorf("got %d missing-template create spans, want one", found)
	}
}
