package store

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrationtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestADatabaseMainMigratedTakesThisBranchsMigrationsLast(t *testing.T) {
	t.Parallel()
	base := migrationtest.LoadBase(t)
	head, err := migrations.All()
	if err != nil {
		t.Fatalf("read embedded migrations: %v", err)
	}
	added, err := migrationtest.AddedVersions(base, head)
	if err != nil {
		t.Fatal(err)
	}
	newest := base[len(base)-1].Version
	if len(head) > 0 {
		newest = max(newest, head[len(head)-1].Version)
	}
	t.Logf("change base holds %d migrations; this tree adds %d: %v", len(base), len(added), added)

	ctx := testwait.Context(t)
	store := emptyStore(t)
	if applied, err := store.migrate(ctx, base); err != nil || applied != len(base) {
		t.Fatalf("apply the change base to an empty database: applied %d of %d, error %v", applied, len(base), err)
	}
	if applied, err := store.Migrate(ctx); err != nil || applied != len(added) {
		t.Fatalf("upgrade after the change base: applied %d, want %d (%v), error %v", applied, len(added), added, err)
	}
	for _, version := range added {
		var count int
		if err := store.Pool().QueryRow(ctx, `select count(*) from schema_version where version = $1`, version).Scan(&count); err != nil || count != 1 {
			t.Errorf("upgrade recorded migration %d %d times, want once, error %v", version, count, err)
		}
	}
	if got, err := store.SchemaVersion(ctx); err != nil || got != newest {
		t.Errorf("schema version after upgrade = %d, want %d, error %v", got, newest, err)
	}
}
