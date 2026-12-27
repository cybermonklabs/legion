package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

func migrationSet(files map[string]string) fstest.MapFS {
	set := fstest.MapFS{}
	for name, text := range files {
		set[migrationsDir+"/"+name] = &fstest.MapFile{Data: []byte(text)}
	}
	return set
}

func migrationNames(migrations []pgmigrate.Migration) []string {
	names := make([]string, len(migrations))
	for i, m := range migrations {
		names[i] = m.Name
	}
	return names
}

func TestTheChangeKeepsTheBasesOwnFiles(t *testing.T) {
	t.Parallel()
	base := migrationSet(map[string]string{
		"9_kept.up.sql":    "create table kept (id bigint);\n",
		"10_edited.up.sql": "create table edited (id bigint);\n",
		"11_gone.up.sql":   "create table gone (id bigint);\n",
	})
	head := migrationSet(map[string]string{
		"9_kept.up.sql":                 "create table kept (id bigint);\n",
		"10_edited.up.sql":              "create table edited (id text);\n",
		"20261207120000_second.up.sql":  "alter table kept add column second text;\n",
		"20261207110000_first.up.sql":   "alter table kept add column first text;\n",
		"20261207110000_first.down.sql": "alter table kept drop column first;\n",
	})
	ch, err := readChange(base, head)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := migrationNames(ch.added), []string{"20261207110000_first.up.sql", "20261207120000_second.up.sql"}; !slices.Equal(got, want) {
		t.Errorf("the change adds %v, want %v", got, want)
	}
	set, migrations, err := ch.prefix(1)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := migrationNames(migrations), []string{"9_kept.up.sql", "10_edited.up.sql", "11_gone.up.sql", "20261207110000_first.up.sql"}; !slices.Equal(got, want) {
		t.Errorf("the first addition's prefix is %v, want %v", got, want)
	}
	if got, want := string(set["migrations/10_edited.up.sql"].Data), "create table edited (id bigint);\n"; got != want {
		t.Errorf("the prefix holds %q of the file that the head edits, want the base's %q", got, want)
	}
	if _, leaked := ch.base["migrations/20261207110000_first.up.sql"]; leaked {
		t.Error("building a prefix added a file to the base")
	}
}

func TestOnlyAStagedBaseIsABase(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, row := range []struct {
		state  string
		noBase bool
	}{
		{"base", false},
		{"none", true},
		{"unset", true},
	} {
		file := filepath.Join(dir, row.state, "state")
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(row.state+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if base, err := stagedBase(file); errors.Is(err, errNoBase) != row.noBase || (base == nil) != row.noBase {
			t.Errorf("state %q gives base %v and error %v, want no base %t", row.state, base, err, row.noBase)
		}
	}
	if _, err := stagedBase(""); !errors.Is(err, errNoBase) {
		t.Errorf("a run that names no state gives %v, want no base", err)
	}
	if _, err := stagedBase(filepath.Join(dir, "missing")); err == nil || errors.Is(err, errNoBase) {
		t.Errorf("a state that cannot be read gives %v, want an error of its own", err)
	}
}
