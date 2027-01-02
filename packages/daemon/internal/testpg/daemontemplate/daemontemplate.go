// Package daemontemplate gives a database the form of the daemon's test template. testpg.Main makes
// that template in each test process, and cmd/buildtemplate makes it once in a Bazel snapshot of a
// PostgreSQL server, which a test process on a server restored from the snapshot borrows.
package daemontemplate

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

// SnapshotName is the name of the template in the Bazel snapshot (testdb.Steps.Snapshot).
const SnapshotName = "legion_daemon_snapshot"

// Migrate applies every migration of the daemon to the empty database at dsn and builds the claim
// indexes that the daemon builds after them.
func Migrate(ctx context.Context, dsn string) error {
	st, err := store.Open(ctx, dsn)
	if err != nil {
		return fmt.Errorf("open the template database: %w", err)
	}
	defer st.Close()
	if _, err := st.Migrate(ctx); err != nil {
		return err
	}
	return st.BuildClaimIndexes(ctx)
}

// BuildSnapshot makes SnapshotName on the Bazel snapshot action's server, which listens in
// socketDir.
func BuildSnapshot(socketDir string) error {
	return testdb.BuildSnapshot(socketDir, SnapshotName, Migrate)
}

// SnapshotTime is the time of the newest migration, in its name. The snapshot action's server
// clock stands at it or later, so a row that a migration writes with now() is no earlier than
// every row that a migration dates itself, as in a served database.
func SnapshotTime() (time.Time, error) {
	all, err := store.Migrations()
	if err != nil {
		return time.Time{}, err
	}
	if len(all) == 0 {
		return time.Time{}, fmt.Errorf("the daemon has no migrations")
	}
	newest := slices.MaxFunc(all, func(a, b migrations.Migration) int { return cmp.Compare(a.Version, b.Version) })
	at, err := time.Parse("20060102150405", strconv.Itoa(newest.Version))
	if err != nil {
		return time.Time{}, fmt.Errorf("read the time in the version of the newest migration %s: %w", newest.Name, err)
	}
	return at, nil
}
