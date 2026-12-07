//go:build twobuild

package main

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/pgmigrate/pgmigratetest"
)

// The L-only release, a release holding neither L nor N, and the head each boot on the two
// histories that skip L: (b) L was pending over seeded rows, and (c) the head migrated from empty.
// Both old releases use the base's own server, the commit DISPATCH_MIGRATION_BASE names
// (twobuild_supersede_builds_test.go). Both carry before; only the L-only release carries L, and
// neither carries N. Both readers that boot over the head's skip row are the ones that base
// ships. History (b) reaches the version before L with that base's runner alone, starting no
// server, since a release's code may read what L makes. Both histories are prepared as the
// store's three-way test prepares its own
// (pgmigratetest.PrepareSuperseded). With DISPATCH_MIGRATION_BASE unset the row skips outside CI
// and fails in CI (migrationBase); the real previous-release probe also skips when
// DISPATCH_PREVIOUS_BUILD is unset.
func TestTheReleaseBeforeBootsOnBothSupersededHistories(t *testing.T) {
	page := lanePage(t)
	builds := supersedeRowsBuildsOf(t, page)
	_, nats := multiprocessNATS(t)
	prepare := func(t *testing.T, kind, url string, conn *pgx.Conn, history pgmigratetest.SupersedeHistory) {
		t.Helper()
		if err := pgmigratetest.PrepareSuperseded(context.Background(), history, pgmigratetest.SupersedeSteps{
			Through: func(_ context.Context, version int) error {
				return builds.migrateThroughWithBase(t, kind, url, conn, version)
			},
			Head: func(context.Context) error {
				supersedeRowsBoot(t, kind, url, nats, builds.head)
				return nil
			},
			Exec: func(ctx context.Context, statement string) error {
				_, err := conn.Exec(ctx, statement)
				return err
			},
		}); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
	}
	_, pending, empty := pgmigratetest.SupersedeRowsCase().Histories(builds.before.Version, builds.landed.Version)
	rebooted := builds.head
	rebooted.name += ", rebooted after both rollbacks"
	for _, history := range []struct {
		kind    string
		history pgmigratetest.SupersedeHistory
	}{
		{kind: "kind (b), L pending", history: pending},
		{kind: "kind (c), empty", history: empty},
	} {
		t.Run(history.kind, func(t *testing.T) {
			// Unlike history (b), a fresh head database records the head's real texts. The
			// ordinary scenario excludes that history alone when shared files were edited;
			// the base's reader remains unchanged.
			if history.history.HeadFirst() {
				if differ := sharedMigrationDifferences(t, builds.base, builds.baseMigrations, builds.headMigrations); len(differ) > 0 {
					t.Skipf("%s: real migration files shared with the base %s have different bytes: %v; a fresh head database records the head's texts, which the unchanged base reader may refuse",
						history.kind, builds.base, differ)
				}
			}
			url, conn := supersedeRowsDatabase(t, history.kind)
			prepare(t, history.kind, url, conn, history.history)
			supersedeRowsRecords(t, history.kind, conn, builds.landed, builds.superseding)
			supersedeRowsIntact(t, history.kind, "after the head migrated", conn)
			snapshot := supersedeRowsSnapshot(t, history.kind, conn)
			for _, release := range []supersedeRelease{builds.landedBase, builds.plainBase, rebooted} {
				supersedeRowsBoot(t, history.kind, url, nats, release)
				supersedeRowsIntact(t, history.kind, "after "+release.name, conn)
				supersedeRowsUnchanged(t, history.kind, release.name, conn, snapshot)
			}
		})
	}
	// The previous release migrates the empty database first, as laneDatabase has it do: a
	// database this tree migrated from empty records this tree's text of each migration edited
	// under a replaces line since that release, which the previous release refuses.
	t.Run("previous release upgrades through a skip and rolls back cleanly", func(t *testing.T) {
		previous := openPreviousBuild(t)
		const kind = "kind (b), L pending, after the previous release migrated it from empty"
		url, conn := supersedeRowsDatabase(t, kind)
		release := supersedeRelease{
			name:   "the previous release " + previous.commit + ", migrating the empty database",
			binary: previous.path("envoy-dispatch"), webDist: previous.path("web"), commit: previous.commit,
		}
		supersedeRowsBoot(t, kind, url, nats, release)
		prepare(t, kind, url, conn, pending)
		supersedeRowsRecords(t, kind, conn, builds.landed, builds.superseding)
		supersedeRowsIntact(t, kind, "after the head migrated", conn)
		snapshot := supersedeRowsSnapshot(t, kind, conn)
		release.name = "the previous release " + previous.commit + ", holding neither L nor N"
		afterPrevious := builds.head
		afterPrevious.name += ", rebooted after the previous release"
		for _, release := range []supersedeRelease{release, afterPrevious} {
			supersedeRowsBoot(t, kind, url, nats, release)
			supersedeRowsIntact(t, kind, "after "+release.name, conn)
			supersedeRowsUnchanged(t, kind, release.name, conn, snapshot)
		}
	})
}

// supersedeRowsBoot boots release on url and waits for it to be healthy; requires its /healthz to
// name release's commit, null for this tree's unstamped builds, so each boot is known to be the
// build its name says; reads GET /api/v1/projects through it, a read of the database's own rows;
// and stops it as a deploy does.
func supersedeRowsBoot(t *testing.T, kind, url, nats string, release supersedeRelease) {
	t.Helper()
	t.Logf("%s: booting %s", kind, release.name)
	p := startDispatchProcessWith(t, url, dispatchOptions{
		NATSURL: nats, SigningKey: multiprocessSigningKey, Binary: release.binary, WebDist: release.webDist,
	})
	p.waitHealthy(t)
	var health struct {
		Commit        *string `json:"commit"`
		SchemaVersion *int64  `json:"schema_version"`
	}
	getJSON(t, p, "/healthz", &health)
	commit, want := "null", "null"
	if health.Commit != nil {
		commit = *health.Commit
	}
	if release.commit != "" {
		want = release.commit
	}
	if (health.Commit == nil) != (release.commit == "") || commit != want {
		t.Fatalf("%s: %s answers /healthz commit %s; want %s", kind, release.name, commit, want)
	}
	projects := getJSON(t, p, "/api/v1/projects", nil)
	stop(t, p)
	schema := "null"
	if health.SchemaVersion != nil {
		schema = strconv.FormatInt(*health.SchemaVersion, 10)
	}
	t.Logf("%s: %s (/healthz commit %s, schema_version %s) served GET /api/v1/projects (%d bytes) and stopped",
		kind, release.name, commit, schema, len(projects))
}

// supersedeRowsDatabase is an empty database of t's own and a connection to it, which closes
// before the database is dropped, since cleanups run last in, first out.
func supersedeRowsDatabase(t *testing.T, kind string) (string, *pgx.Conn) {
	t.Helper()
	url := storetest.Empty(t)
	conn, err := pgx.Connect(context.Background(), url)
	if err != nil {
		t.Fatalf("%s: connect to the empty database: %v", kind, err)
	}
	t.Cleanup(func() {
		if err := conn.Close(context.Background()); err != nil {
			t.Errorf("%s: close the database connection: %v", kind, err)
		}
	})
	return url, conn
}

// The missing L row and an applied checksum are nonfatal: a broken skip must still reach the
// L-only boot, so a negative control can show whether that release tries to run L's text.
func supersedeRowsRecords(t *testing.T, kind string, conn *pgx.Conn, landed, superseding pgmigrate.Migration) {
	t.Helper()
	for _, migration := range []pgmigrate.Migration{landed, superseding} {
		var name, checksum, applied sql.NullString
		var by sql.NullInt64
		err := conn.QueryRow(context.Background(), `select name, checksum, applied_checksum, superseded_by
			from schema_migrations where version = $1`, migration.Version).Scan(&name, &checksum, &applied, &by)
		if errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("%s: schema_migrations has no row for %s", kind, migration.Name)
			continue
		}
		if err != nil {
			t.Fatalf("%s: read the row for %s: %v", kind, migration.Name, err)
		}
		want := migration.RecordedIdentity()
		if !name.Valid || !checksum.Valid || name.String != want.Name || checksum.String != want.Checksum {
			t.Errorf("%s: version %d records name=%+v checksum=%+v; want %s", kind, migration.Version, name, checksum, want)
		}
		if migration.Version == landed.Version {
			if applied.Valid {
				t.Errorf("%s: skipped L version %d has applied_checksum %q; want SQL NULL, since none of L's text ran", kind, landed.Version, applied.String)
			}
			if !by.Valid || by.Int64 != int64(superseding.Version) {
				t.Errorf("%s: skipped L version %d has superseded_by=%+v; want %d", kind, landed.Version, by, superseding.Version)
			}
		} else {
			if !applied.Valid || applied.String != superseding.Checksum || by.Valid {
				t.Errorf("%s: N version %d records applied_checksum=%+v superseded_by=%+v; want %s and SQL NULL", kind, superseding.Version, applied, by, superseding.Checksum)
			}
		}
		t.Logf("%s: version %d records %s; applied_checksum=%+v superseded_by=%+v", kind, migration.Version, want, applied, by)
	}
}

func supersedeRowsIntact(t *testing.T, kind, when string, conn *pgx.Conn) {
	t.Helper()
	ctx := context.Background()
	var marker bool
	if err := conn.QueryRow(ctx, "select to_regclass($1) is not null", pgmigratetest.SupersedeRowsMarker).Scan(&marker); err != nil {
		t.Fatalf("%s: %s: read %s: %v", kind, when, pgmigratetest.SupersedeRowsMarker, err)
	}
	if marker {
		t.Errorf("%s: %s: %s exists; L's text ran after it was skipped", kind, when, pgmigratetest.SupersedeRowsMarker)
	}
	rows, err := conn.Query(ctx, pgmigratetest.SupersedeRowsCheck)
	if err != nil {
		t.Fatalf("%s: %s: read the named rows: %v", kind, when, err)
	}
	var id, wantContents, wantKey string
	var contents, key sql.NullString
	count, err := pgx.ForEachRow(rows, []any{&id, &wantContents, &wantKey, &contents, &key}, func() error {
		if !contents.Valid || !key.Valid || contents.String != wantContents || key.String != wantKey {
			t.Errorf("%s: %s: row %s has contents=%+v key=%+v; want %q and %q", kind, when, id, contents, key, wantContents, wantKey)
		}
		t.Logf("%s: %s: row %s has contents=%+v key=%+v; want %q and %q", kind, when, id, contents, key, wantContents, wantKey)
		return nil
	})
	if err != nil {
		t.Fatalf("%s: %s: scan the named rows: %v", kind, when, err)
	}
	if count.RowsAffected() != 3 {
		t.Errorf("%s: %s: checked %d named rows; want amber, birch and cedar", kind, when, count.RowsAffected())
	}
}

// Keep nulls and applied_at, not just identities: even an update to a skip's timestamp changes
// the snapshot. No other table is compared; each process may register itself or publish a page.
func supersedeRowsSnapshot(t *testing.T, kind string, conn *pgx.Conn) string {
	t.Helper()
	var snapshot string
	if err := conn.QueryRow(context.Background(), `select coalesce(jsonb_agg(to_jsonb(m) order by m.version), '[]'::jsonb)::text
		from (select version, applied_at, name, checksum, applied_checksum, superseded_by from schema_migrations) m`).Scan(&snapshot); err != nil {
		t.Fatalf("%s: snapshot every schema_migrations row: %v", kind, err)
	}
	return snapshot
}

func supersedeRowsUnchanged(t *testing.T, kind, which string, conn *pgx.Conn, want string) {
	t.Helper()
	if got := supersedeRowsSnapshot(t, kind, conn); got != want {
		t.Errorf("%s: %s changed schema_migrations (including applied_at):\nbefore: %s\nafter: %s", kind, which, want, got)
	} else {
		t.Logf("%s: %s left every schema_migrations row unchanged, including applied_at", kind, which)
	}
}
