// Package daemontemplate gives a database the form of the daemon's test template. testpg.Main makes
// that template in each test process, and cmd/buildtemplate makes it once in a Bazel snapshot of a
// PostgreSQL server, which a test process on a server restored from the snapshot borrows.
package daemontemplate

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

// snapshotPrefix begins the name of the template in the Bazel snapshot (SnapshotName).
const snapshotPrefix = "legion_daemon_snapshot_"

// SnapshotName is the name of the template in the Bazel snapshot (testdb.Steps.Snapshot):
// snapshotPrefix and the start of a digest of the name and the text of each of the daemon's
// migrations and of the statement of each claim index that Migrate builds after them. So a test
// binary finds no template that other migrations or other claim indexes made.
func SnapshotName() (string, error) {
	all, err := store.Migrations()
	if err != nil {
		return "", err
	}
	h := sha256.New()
	for _, migration := range all {
		_, _ = fmt.Fprintf(h, "%s\x00%d\x00", migration.Name, len(migration.SQL))
		h.Write([]byte(migration.SQL))
	}
	for _, build := range store.ClaimIndexBuilds() {
		_, _ = fmt.Fprintf(h, "claim index\x00%d\x00", len(build))
		h.Write([]byte(build))
	}
	return snapshotPrefix + hex.EncodeToString(h.Sum(nil))[:16], nil
}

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

// BuildSnapshot makes the template SnapshotName on the Bazel snapshot action's server, which
// listens in socketDir, and returns its name.
func BuildSnapshot(socketDir string) (string, error) {
	name, err := SnapshotName()
	if err != nil {
		return "", err
	}
	return name, testdb.BuildSnapshot(socketDir, name, Migrate)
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
