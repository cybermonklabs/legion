package store

import (
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/pgmigrate/pgmigratetest"
)

// The broker's runner judges what broker_schema_migrations records of each version against the
// set's file of that version before it applies anything, by the rule
// pgmigratetest.RunIdentityChecks holds it to.
func TestMigrateJudgesTheRecordedIdentityOfEveryVersion(t *testing.T) {
	pgmigratetest.RunIdentityChecks(t, versionTable, func(t *testing.T) (pgmigratetest.Database, pgmigratetest.Migrate) {
		s := emptySchemaStore(t)
		return s.Pool, s.migrateAll
	})
}

// The table a runner from before identities leaves records a version for every file
// of the shipped set and no name. Explicit migration fills every row and refuses
// none (pgmigratetest.CheckVersionsOfAnEarlierRunner, which simulates that table).
// The read-only check is `envoy-broker versions`, on the store's own pool.
func TestTheShippedSetMatchesADatabaseAnEarlierRunnerMigrated(t *testing.T) {
	migration := preparedMigrationStore(t)
	s := migration.store
	migrations, err := pgmigrate.Load(migrationFiles, "migrations")
	if err != nil {
		t.Fatalf("load the shipped set: %v", err)
	}
	pgmigratetest.CheckVersionsOfAnEarlierRunner(t, versionTable, s.Pool, migration.MigrateAll, s.CheckVersions, len(migrations))
}
