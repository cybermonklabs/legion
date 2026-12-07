//go:build twobuild

package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/pgmigrate/pgmigratetest"
)

// supersedeRowsReleases adds the shared before/L/N fixture to this tree through build overlays,
// as nextRelease does for edited files. No fixture migration is written into the checkout.
func supersedeRowsReleases(t *testing.T) (releaseBefore, releaseL, releaseLN string, landed, superseding pgmigrate.Migration) {
	t.Helper()
	storeDir := filepath.Join("..", "..", "internal", "dispatch", "store")
	set, err := pgmigrate.Load(os.DirFS(storeDir), "migrations")
	if err != nil {
		t.Fatalf("load this tree's migrations: %v", err)
	}
	if len(set) == 0 {
		t.Fatal("this tree has no migrations")
	}
	maxVersion := set[len(set)-1].Version
	const timestamp = "20060102150405"
	newest, err := time.Parse(timestamp, strconv.Itoa(maxVersion))
	if err != nil {
		t.Fatalf("parse newest migration version %d as a UTC timestamp: %v", maxVersion, err)
	}
	var versions [3]int
	previous := maxVersion
	for i := range versions {
		digits := newest.Add(time.Duration(i+1) * time.Second).UTC().Format(timestamp)
		version, err := strconv.Atoi(digits)
		if err != nil || len(digits) != 14 || version <= previous || version <= maxVersion {
			t.Fatalf("fixture version %q must be a 14-digit UTC timestamp greater than %d and %d: %v", digits, previous, maxVersion, err)
		}
		versions[i], previous = version, version
	}
	beforeVer, landedVer, supersedingVer := versions[0], versions[1], versions[2]
	beforeName := fmt.Sprintf("%d_supersede_rows.up.sql", beforeVer)
	landedName := fmt.Sprintf("%d_supersede_old_keys.up.sql", landedVer)
	supersedingName := fmt.Sprintf("%d_supersede_new_keys.up.sql", supersedingVer)
	files := pgmigratetest.SupersedeRowsFiles(beforeName, landedName, supersedingName)
	dir := t.TempDir()
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatalf("write fixture migration %s: %v", name, err)
		}
	}
	fixture, err := pgmigrate.Load(os.DirFS(dir), ".")
	if err != nil {
		t.Fatalf("load supersede rows fixture: %v", err)
	}
	migrationsDir, err := filepath.Abs(filepath.Join(storeDir, "migrations"))
	if err != nil {
		t.Fatal(err)
	}
	build := func(name string, names ...string) string {
		t.Helper()
		replace := make(map[string]string, len(names))
		for _, name := range names {
			replace[filepath.Join(migrationsDir, name)] = filepath.Join(dir, name)
		}
		overlay, err := json.Marshal(map[string]map[string]string{"Replace": replace})
		if err != nil {
			t.Fatalf("marshal %s overlay: %v", name, err)
		}
		overlayFile := filepath.Join(t.TempDir(), "overlay.json")
		if err := os.WriteFile(overlayFile, overlay, 0o644); err != nil {
			t.Fatalf("write %s overlay: %v", name, err)
		}
		return cmdtest.BuildCommand(t, cmdtest.Command{Name: name, Flags: []string{"-overlay", overlayFile}})
	}
	return build("envoy-dispatch-supersede-before", beforeName),
		build("envoy-dispatch-supersede-landed", beforeName, landedName),
		build("envoy-dispatch-supersede-head", beforeName, landedName, supersedingName),
		fixture[1], fixture[2]
}

// The L-only release, a release holding neither L nor N, and the head each boot on the two
// histories that skip L: (b) L was pending over seeded rows, and (c) the head migrated from empty.
// Only the real previous-release probe skips when DISPATCH_PREVIOUS_BUILD is unset.
func TestTheReleaseBeforeBootsOnBothSupersededHistories(t *testing.T) {
	thisTree := cmdtest.Build(t, "envoy-dispatch")
	releaseBefore, releaseL, releaseLN, landed, superseding := supersedeRowsReleases(t)
	_, nats := multiprocessNATS(t)
	page := lanePage(t)
	boot := func(t *testing.T, kind, url, binary, webDist, which string) {
		t.Helper()
		t.Logf("%s: booting %s", kind, which)
		p := startDispatchProcessWith(t, url, dispatchOptions{
			NATSURL: nats, SigningKey: multiprocessSigningKey, Binary: binary, WebDist: webDist,
		})
		p.waitHealthy(t)
		getJSON(t, p, "/api/v1/projects", nil)
		stop(t, p)
		t.Logf("%s: %s served GET /api/v1/projects and stopped", kind, which)
	}
	for _, history := range []struct {
		kind    string
		pending bool
	}{
		{kind: "kind (b), L pending", pending: true},
		{kind: "kind (c), empty"},
	} {
		t.Run(history.kind, func(t *testing.T) {
			url, conn := supersedeRowsDatabase(t, history.kind)
			if history.pending {
				boot(t, history.kind, url, releaseBefore, page, "releaseBefore, holding before alone")
				supersedeRowsSeed(t, history.kind, conn, pgmigratetest.SupersedeRowsSeedBefore, "the form before L")
			}
			boot(t, history.kind, url, releaseLN, page, "releaseLN, holding L and N")
			if !history.pending {
				supersedeRowsSeed(t, history.kind, conn, pgmigratetest.SupersedeRowsSeedNew, "N's new form")
			}
			supersedeRowsRecords(t, history.kind, conn, landed, superseding)
			supersedeRowsIntact(t, history.kind, "after the head migrated", conn)
			snapshot := supersedeRowsSnapshot(t, history.kind, conn)
			for _, release := range []struct{ binary, which string }{
				{releaseL, "releaseL, holding L and not N"},
				{thisTree, "thisTree, holding neither L nor N"},
				{releaseLN, "releaseLN, rebooted after both rollbacks"},
			} {
				boot(t, history.kind, url, release.binary, page, release.which)
				supersedeRowsIntact(t, history.kind, "after "+release.which, conn)
				supersedeRowsUnchanged(t, history.kind, release.which, conn, snapshot)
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
		previousBinary, previousWeb := previous.path("envoy-dispatch"), previous.path("web")
		boot(t, kind, url, previousBinary, previousWeb, "the previous release, migrating the empty database")
		boot(t, kind, url, releaseBefore, page, "releaseBefore, holding before alone")
		supersedeRowsSeed(t, kind, conn, pgmigratetest.SupersedeRowsSeedBefore, "the form before L")
		boot(t, kind, url, releaseLN, page, "releaseLN, holding L and N")
		supersedeRowsRecords(t, kind, conn, landed, superseding)
		supersedeRowsIntact(t, kind, "after the head migrated", conn)
		snapshot := supersedeRowsSnapshot(t, kind, conn)
		for _, release := range []struct{ binary, webDist, which string }{
			{previousBinary, previousWeb, "the previous release, holding neither L nor N"},
			{releaseLN, page, "releaseLN, rebooted after the previous release"},
		} {
			boot(t, kind, url, release.binary, release.webDist, release.which)
			supersedeRowsIntact(t, kind, "after "+release.which, conn)
			supersedeRowsUnchanged(t, kind, release.which, conn, snapshot)
		}
	})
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

func supersedeRowsSeed(t *testing.T, kind string, conn *pgx.Conn, text, form string) {
	t.Helper()
	if _, err := conn.Exec(context.Background(), text); err != nil {
		t.Fatalf("%s: seed rows in %s: %v", kind, form, err)
	}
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
