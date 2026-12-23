package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const (
	first  = "create table first (id integer);\n"
	second = "create table second (id integer);\n"
)

// store writes a store directory whose migrations directory holds 0001_first and 0002_second.
func store(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "migrations"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"0001_first.up.sql": first, "0002_second.up.sql": second} {
		if err := os.WriteFile(filepath.Join(dir, "migrations", name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// want is N+1's text of the file name holding text, written here from the row's rule rather than
// read back from the code under test: the text, the edit's comment and the replaces line that names
// the file's sha256.
func want(name, text string) string {
	sum := sha256.Sum256([]byte(text))
	return text + "\n-- an edit of release N+1\n-- replaces: " + name + " sha256:" + hex.EncodeToString(sum[:]) + "\n"
}

// Each set gets a directory of its own, named by its files joined with commas, holding N+1's text
// of each, and the pre-merge check accepts each edit against the tree's files.
func TestEachSetGetsTheEditedTextOfEachOfItsFiles(t *testing.T) {
	t.Parallel()
	dir, out := store(t), t.TempDir()
	var stderr bytes.Buffer
	if code := run([]string{"--store", dir, "--out", out, "0001_first.up.sql", "0001_first.up.sql,0002_second.up.sql"}, &stderr); code != 0 {
		t.Fatalf("run exited %d: %s", code, stderr.String())
	}
	base := fstest.MapFS{
		"migrations/0001_first.up.sql":  {Data: []byte(first)},
		"migrations/0002_second.up.sql": {Data: []byte(second)},
	}
	for set, files := range map[string]map[string]string{
		"0001_first.up.sql":                    {"0001_first.up.sql": first},
		"0001_first.up.sql,0002_second.up.sql": {"0001_first.up.sql": first, "0002_second.up.sql": second},
	} {
		entries, err := os.ReadDir(filepath.Join(out, set))
		if err != nil || len(entries) != len(files) {
			t.Fatalf("%s holds %d files, %v; want %d", set, len(entries), err, len(files))
		}
		head := fstest.MapFS{}
		for path, file := range base {
			head[path] = file
		}
		for name, text := range files {
			got, err := os.ReadFile(filepath.Join(out, set, name))
			if err != nil || string(got) != want(name, text) {
				t.Errorf("%s/%s = %q, %v; want %q", set, name, got, err, want(name, text))
			}
			head["migrations/"+name] = &fstest.MapFile{Data: got}
		}
		baseSet, err := pgmigrate.Load(base, "migrations")
		if err != nil {
			t.Fatal(err)
		}
		headSet, err := pgmigrate.Load(head, "migrations")
		if err != nil {
			t.Fatalf("%s: the edited files do not load: %v", set, err)
		}
		var report strings.Builder
		check := pgmigrate.CheckEdits("dispatch", pgmigrate.StatementRule, baseSet, headSet)
		check.Write(&report)
		if len(check.Refusals) != 0 || check.Declared != len(files) {
			t.Errorf("%s: the pre-merge check declares %d of %d edits, refuses %d:\n%s", set, check.Declared, len(files), len(check.Refusals), report.String())
		}
	}
}

// A set that edits a file a baseline covers names that baseline in <set>.left-out, which the build
// leaves out of release N+1; a set that edits no file a baseline covers names none.
func TestASetNamesEachBaselineThatCoversAnEditedFile(t *testing.T) {
	t.Parallel()
	dir, out := store(t), t.TempDir()
	ordinary, err := pgmigrate.Load(os.DirFS(dir), "migrations")
	if err != nil {
		t.Fatal(err)
	}
	baseline := "-- pgmigrate:baseline\n-- pgmigrate:from " + strings.Repeat("a", 40) + "\n-- pgmigrate:release " + strings.Repeat("b", 40) + "\n" +
		pgmigrate.CoveredRecord(ordinary[0]).Line() + "\n" + first
	if err := os.WriteFile(filepath.Join(dir, "migrations", "0003_baseline.up.sql"), []byte(baseline), 0o644); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	if code := run([]string{"--store", dir, "--out", out, "0001_first.up.sql", "0002_second.up.sql"}, &stderr); code != 0 {
		t.Fatalf("run exited %d: %s", code, stderr.String())
	}
	for set, listed := range map[string]string{"0001_first.up.sql": "0003_baseline.up.sql\n", "0002_second.up.sql": ""} {
		if got, err := os.ReadFile(filepath.Join(out, set+".left-out")); err != nil || string(got) != listed {
			t.Errorf("%s.left-out = %q, %v; want %q", set, got, err, listed)
		}
	}
}

// A file the store does not hold, and a call without a store, an out or a set, are refused.
func TestARunWithoutItsInputsIsRefused(t *testing.T) {
	t.Parallel()
	dir := store(t)
	for name, row := range map[string]struct {
		args []string
		code int
	}{
		"an unknown file": {[]string{"--store", dir, "--out", t.TempDir(), "0003_third.up.sql"}, 1},
		"no store":        {[]string{"--out", t.TempDir(), "0001_first.up.sql"}, 2},
		"no out":          {[]string{"--store", dir, "0001_first.up.sql"}, 2},
		"no set":          {[]string{"--store", dir, "--out", t.TempDir()}, 2},
	} {
		var stderr bytes.Buffer
		if code := run(row.args, &stderr); code != row.code {
			t.Errorf("%s: run exited %d; want %d (%s)", name, code, row.code, stderr.String())
		}
	}
}
