package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const (
	migrationsDir = "migrations"
	versionTable  = "schema_migrations"
	storeDir      = "packages/envoy/internal/dispatch/store"
)

type change struct {
	base           fstest.MapFS
	baseMigrations []pgmigrate.Migration
	added          []pgmigrate.Migration
}

func readChange(base, head fs.FS) (change, error) {
	ch := change{base: fstest.MapFS{}}
	entries, err := fs.ReadDir(base, migrationsDir)
	if err != nil {
		return change{}, fmt.Errorf("list the base's migrations: %w", err)
	}
	for _, entry := range entries {
		name := path.Join(migrationsDir, entry.Name())
		data, err := fs.ReadFile(base, name)
		if err != nil {
			return change{}, fmt.Errorf("read the base's migrations: %w", err)
		}
		ch.base[name] = &fstest.MapFile{Data: data}
	}
	if ch.baseMigrations, err = pgmigrate.LoadBuilt(ch.base, migrationsDir); err != nil {
		return change{}, fmt.Errorf("load the base's migrations: %w", err)
	}
	held := map[int]bool{}
	for _, m := range ch.baseMigrations {
		held[m.Version] = true
	}
	headMigrations, err := pgmigrate.LoadBuilt(head, migrationsDir)
	if err != nil {
		return change{}, fmt.Errorf("load the head's migrations: %w", err)
	}
	for _, m := range headMigrations {
		if !held[m.Version] {
			ch.added = append(ch.added, m)
		}
	}
	return ch, nil
}

func (ch change) prefix(n int) (fstest.MapFS, []pgmigrate.Migration, error) {
	set := maps.Clone(ch.base)
	for _, m := range ch.added[:n] {
		set[path.Join(migrationsDir, m.Name)] = &fstest.MapFile{Data: []byte(m.SQL)}
	}
	migrations, err := pgmigrate.LoadBuilt(set, migrationsDir)
	return set, migrations, err
}

var errNoBase = errors.New("no change base: run the target with LEGION_BASE_SHA and LEGION_BASE_SNAPSHOTS set, as bazel/change_base.bzl says")

func stagedBase(stateFile string) (fs.FS, error) {
	if stateFile == "" {
		return nil, errNoBase
	}
	state, err := os.ReadFile(stateFile)
	if err != nil {
		return nil, fmt.Errorf("read the change base's state: %w", err)
	}
	if got := strings.TrimSpace(string(state)); got != "base" {
		return nil, fmt.Errorf("%w (its state is %q)", errNoBase, got)
	}
	return os.DirFS(filepath.Join(filepath.Dir(stateFile), "files", filepath.FromSlash(storeDir))), nil
}

func verifyRecorded(ctx context.Context, conn *pgx.Conn, migrations []pgmigrate.Migration) error {
	recorded, err := pgmigrate.ReadRecorded(ctx, conn, versionTable)
	if err != nil {
		return err
	}
	check := pgmigrate.CheckRecorded(migrations, recorded)
	if !check.OK() || len(check.Pending) > 0 || len(check.Backfills) > 0 {
		return errors.Join(fmt.Errorf("%s does not record exactly the %d migrations of its prefix: %d recorded, no file for %v, pending %v, unnamed %d",
			versionTable, len(migrations), check.Recorded, check.NoFile, check.Pending, len(check.Backfills)), errors.Join(check.Refusals...))
	}
	for _, row := range recorded {
		if row.Applied == "" {
			return fmt.Errorf("%s records no applied text of %s", versionTable, row.Identity.Name)
		}
	}
	return nil
}
