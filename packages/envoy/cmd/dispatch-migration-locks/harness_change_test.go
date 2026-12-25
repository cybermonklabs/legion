package main

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// storeDir holds the migrations directory, from the repository root.
const storeDir = "packages/envoy/internal/dispatch/store"

// change is a base's migration files and the forward migrations a head adds to them, in the runner's
// order. Base holds every file of the base, one that the head deletes included.
type change struct {
	Base           fstest.MapFS
	BaseMigrations []pgmigrate.Migration
	Added          []pgmigrate.Migration
}

func readChange(base, head fs.FS) (change, error) {
	ch := change{Base: fstest.MapFS{}}
	entries, err := fs.ReadDir(base, "migrations")
	if err != nil {
		return change{}, fmt.Errorf("list the base's migrations: %w", err)
	}
	for _, entry := range entries {
		data, err := fs.ReadFile(base, "migrations/"+entry.Name())
		if err != nil {
			return change{}, fmt.Errorf("read the base's migrations: %w", err)
		}
		ch.Base["migrations/"+entry.Name()] = &fstest.MapFile{Data: data}
	}
	if ch.BaseMigrations, err = pgmigrate.LoadBuilt(ch.Base, "migrations"); err != nil {
		return change{}, fmt.Errorf("load the base's migrations: %w", err)
	}
	inBase := map[int]bool{}
	for _, m := range ch.BaseMigrations {
		inBase[m.Version] = true
	}
	loaded, err := pgmigrate.LoadBuilt(head, "migrations")
	if err != nil {
		return change{}, fmt.Errorf("load the head's migrations: %w", err)
	}
	for _, m := range loaded {
		if !inBase[m.Version] {
			ch.Added = append(ch.Added, m)
		}
	}
	return ch, nil
}

var errNoBase = errors.New("no change base: run the target with LEGION_BASE_SHA and LEGION_BASE_SNAPSHOTS set, as bazel/change_base.bzl says")

// stagedBase is the migration files of the commit that LEGION_BASE_SHA names, as
// bazel/change_base.bzl stages them, or errNoBase where the run names no such commit.
func stagedBase(getenv func(string) string) (fs.FS, error) {
	state := getenv("DISPATCH_MIGRATION_BASE_STATE")
	if state == "" {
		return nil, errNoBase
	}
	file := filepath.Join(cmp.Or(getenv("RUNFILES_DIR"), getenv("TEST_SRCDIR")), filepath.FromSlash(state))
	text, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("read the staged change base's state: %w", err)
	}
	if got := strings.TrimSpace(string(text)); got != "base" {
		return nil, fmt.Errorf("%w (its state is %q)", errNoBase, got)
	}
	return os.DirFS(filepath.Join(filepath.Dir(file), "files", filepath.FromSlash(storeDir))), nil
}

// baseRequired reports whether a run with no change base fails, as one in CI does.
func baseRequired(getenv func(string) string) bool {
	return getenv("GITHUB_ACTIONS") == "true" || getenv("LEGION_BASE_REQUIRED") == "1"
}

func changeBase(t *testing.T) fs.FS {
	t.Helper()
	base, err := stagedBase(os.Getenv)
	if errors.Is(err, errNoBase) && !baseRequired(os.Getenv) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	return base
}
