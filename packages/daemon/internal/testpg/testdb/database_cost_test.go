package testdb

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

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
// template1 and, in its test's cleanup, its drop; a Template's create of its template, which names
// the template's size, with the migrate callback's own migrate span inside it; a Clone's create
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
		if attempts, _ := attrs["attempts"].(float64); want.kind == "drop" && attempts < 1 {
			t.Errorf("the drop span of %s for %s names %v attempts, want the forced drops it sent", want.key, want.db, attrs["attempts"])
		}
	}
	if line, _, ok := spanOf(lines, "migrate", "testdb.Template", template); ok {
		if seconds, _ := line["seconds"].(float64); seconds < waited.Seconds() {
			t.Errorf("the template's migrate span took %gs, less than the %s its callback waited", seconds, waited)
		}
	}
	if _, attrs, ok := spanOf(lines, "create", "testdb.Template", template); ok {
		if bytes, _ := attrs["bytes"].(float64); bytes <= 0 {
			t.Errorf("the template's create span names %v bytes, want its size", attrs["bytes"])
		}
	}
}
