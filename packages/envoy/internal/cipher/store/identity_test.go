package store

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate/pgmigratetest"
)

func TestMigrateJudgesTheRecordedIdentityOfEveryVersion(t *testing.T) {
	pgmigratetest.RunIdentityChecks(t, versionTable, func(t *testing.T) (pgmigratetest.Database, pgmigratetest.Migrate) {
		s := emptySchemaStore(t)
		return s.Pool, s.migrate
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
