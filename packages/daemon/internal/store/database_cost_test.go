package store

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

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
	dir := testdbcost.Divert(t)
	var database string
	t.Run("emptyStore", func(t *testing.T) {
		store := emptyStore(t)
		database = store.pool.Config().ConnConfig.Database
		migrateThrough(t, store, 3)
	})
	lines := spanLines(t, dir)
	for _, want := range []struct {
		kind, key, test string
		attrs           map[string]any
	}{
		{"create", "store.emptyStore", t.Name() + "/emptyStore", map[string]any{"database": "test", "from": "empty"}},
		{"migrate", "daemon.store.migrateThrough", t.Name() + "/emptyStore", nil},
		{"drop", "testdb.Drop", "", map[string]any{"database": "test"}},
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
	}
}
