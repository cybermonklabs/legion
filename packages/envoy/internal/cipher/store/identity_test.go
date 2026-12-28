package store

import (
	"context"
	"errors"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/pgmigrate/pgmigratetest"
)

func TestMigrateJudgesTheRecordedIdentityOfEveryVersion(t *testing.T) {
	pgmigratetest.RunIdentityChecks(t, versionTable, func(t *testing.T) (pgmigratetest.Database, pgmigratetest.Migrate) {
		s := emptySchemaStore(t)
		// The shared harness holds the runner to its own contract, and its refusals are the
		// runner's words, which tell an operator to reset the database. The broker says something
		// else to its operators (refusedMigrations), and earlier_schema_test.go is where those
		// words are held. So this gives the harness the runner's own error, unwrapped.
		return s.Pool, func(ctx context.Context, fsys fs.FS) error {
			err := s.migrate(ctx, fsys)
			var said *migrationRefusal
			if errors.As(err, &said) {
				return said.Unwrap()
			}
			return err
		}
	})
}

func TestTheShippedSetMatchesADatabaseAnEarlierRunnerMigrated(t *testing.T) {
	s := emptySchemaStore(t)
	migrations, err := pgmigrate.Load(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("load the shipped set: %v", err)
	}
	pgmigratetest.CheckVersionsOfAnEarlierRunner(t, versionTable, s.Pool, s.Migrate, s.CheckVersions, len(migrations))
}

// The broker's versions run from 1 to the highest with none left out. pgmigratetest.CheckNumberedOneToN
// says what a gap would let through: a change that fills it later runs after a higher number that a
// deployment has applied already.
func TestTheShippedSetIsNumberedWithoutAGap(t *testing.T) {
	if err := pgmigratetest.CheckNumberedOneToN(migrationFiles, "migrations"); err != nil {
		t.Fatal(err)
	}
	// The control: the same check refuses a set that goes from 1 to 3, for that reason.
	gap := fstest.MapFS{
		"migrations/0001_first.up.sql": {Data: []byte("create table first (id integer);")},
		"migrations/0003_third.up.sql": {Data: []byte("create table third (id integer);")},
	}
	if err := pgmigratetest.CheckNumberedOneToN(gap, "migrations"); err == nil || !strings.Contains(err.Error(), "is numbered 3 where 2 comes next") {
		t.Errorf("a set with versions 1 and 3 answers %v; want it refused for the missing 2", err)
	}
}
