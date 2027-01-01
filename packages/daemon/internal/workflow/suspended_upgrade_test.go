package workflow

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
)

const claimSuspensionRemovedUpgrade = 20261225235301

func upgrade(t *testing.T, pool *pgxpool.Pool, version int) {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	at := slices.IndexFunc(all, func(m migrations.Migration) bool { return m.Version == version })
	if at < 0 {
		t.Fatalf("no embedded migration is stamped %d", version)
	}
	if _, err := pool.Exec(t.Context(), all[at].SQL, pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("run %s: %v", all[at].Name, err)
	}
}
