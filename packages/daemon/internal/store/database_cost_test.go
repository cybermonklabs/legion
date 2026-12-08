package store

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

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

// The package's own helpers record the spans of the database work they do
// (packages/envoy/testdbcost), as database-cost.md's reader reads them: emptyStore's create from
// template1, named for its test, and in that test's cleanup its drop through testdb.Drop, which
// names no test, since the database's create names it; and migrateThrough's run of the migrations
// up to a version as one migrate span of its test on that database.
func TestTheStoreTestHelpersRecordASpanForTheirDatabaseWork(t *testing.T) {
	// Not parallel: testdbcost.Divert moves the process's span lines into this test's directory with
	// t.Setenv, and copies them into the binary's record at the test's end.
	testDSN(t)
	dir := testdbcost.Divert(t)
	var database string
	var bodyEnded float64
	t.Run("emptyStore", func(t *testing.T) {
		store := emptyStore(t)
		database = store.pool.Config().ConnConfig.Database
		migrateThrough(t, store, 3)
		bodyEnded = float64(time.Now().UnixMicro()) / 1e6
	})
	lines := spanLines(t, dir)
	for _, want := range []struct {
		kind, key, test string
		attrs           map[string]any
	}{
		{"create", "store.emptyStore", t.Name() + "/emptyStore", map[string]any{"database": "test", "from": "empty"}},
		{"migrate", "daemon.store.migrateThrough", t.Name() + "/emptyStore", nil},
	} {
		line, attrs, ok := spanOf(lines, want.kind, want.key, database)
		if !ok {
			t.Errorf("no %s span of key %s for %s among the %d lines written", want.kind, want.key, database, len(lines))
			continue
		}
		if line["test"] != want.test || line["error"] != false {
			t.Errorf("%s span of %s for %s: test %v, error %v; want test %q and no error", want.kind, want.key, database, line["test"], line["error"], want.test)
		}
		for name, value := range want.attrs {
			if attrs[name] != value {
				t.Errorf("%s span of %s for %s: %s = %v, want %v", want.kind, want.key, database, name, attrs[name], value)
			}
		}
		if want.kind == "create" || want.kind == "drop" {
			requireStatementOutcome(t, line, want.kind, true)
		}
	}
	var drops []map[string]any
	for _, line := range lines {
		attrs, _ := line["attrs"].(map[string]any)
		if line["kind"] == "drop" && line["key"] == "testdb.Drop" && attrs["db"] == database {
			drops = append(drops, line)
		}
	}
	if len(drops) != 2 {
		t.Fatalf("got %d drops of replaced database %s, want cloneInto's drop and emptyStore's cleanup drop", len(drops), database)
	}
	if drops[0]["start"].(float64) > drops[1]["start"].(float64) {
		drops[0], drops[1] = drops[1], drops[0]
	}
	replacedAt, cleanedAt := drops[0]["start"].(float64), drops[1]["start"].(float64)
	if replacedAt >= bodyEnded || cleanedAt < bodyEnded || replacedAt+drops[0]["seconds"].(float64) > cleanedAt {
		t.Errorf("database %s drops are not ordered around the test body's end: replacement %v, body end %.9f, cleanup %v", database, drops[0], bodyEnded, drops[1])
	}
	for _, drop := range drops {
		if drop["test"] != "" || drop["error"] != false {
			t.Errorf("drop of %s: want no test name and no error, got %v", database, drop)
		}
		requireStatementOutcome(t, drop, "drop", true)
	}
}

func requireStatementOutcome(t *testing.T, line map[string]any, kind string, success bool) {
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
	for i, item := range raw {
		entry, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("statement %d is not an object: %v", i, item)
		}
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
}
