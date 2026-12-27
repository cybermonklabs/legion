package store

import (
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/pgmigrate/pgmigratetest"
)

func TestTheEmbeddedMigrationsPassEveryCheckLoadMakes(t *testing.T) {
	t.Parallel()
	if _, err := pgmigrate.Load(migrationFiles, "migrations"); err != nil {
		t.Fatalf("the embedded migrations fail pgmigrate.Load, which a start leaves to this test: %v", err)
	}
}

func TestEveryMigrationFileIsEmbedded(t *testing.T) {
	t.Parallel()
	if err := pgmigratetest.CheckEmbedsEveryFile(migrationFiles, "migrations"); err != nil {
		t.Fatal(err)
	}
}
