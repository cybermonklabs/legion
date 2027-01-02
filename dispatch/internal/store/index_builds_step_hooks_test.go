//go:build testhooks

package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/internal/pgmigrate"
	"github.com/cybermonklabs/legion/internal/testkit/logtest"
)

// A marked build of a table above the store's bound is recorded as owed and not built: Migrate
// returns within 2 s though H, a transaction that holds a snapshot older than the run, would hold
// a concurrent build of things for as long as it stays open; the version is recorded with no valid
// index of its name; the step logs one line naming the index and its table, with the table's size
// and the bound; and index_build_declarations holds the build's row, owed since its version's
// applied_at. The database's schema_migrations stood before the run without
// index_build_declarations, as an earlier runner left it, and the run's preparation creates that
// table too. The control is the runner before the size split, which builds things_kind and waits
// for H until the test's bound ends the run.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the step's line, and it holds Migrate to 2 s of wall time.
func TestTheStepRecordsAMarkedBuildOnALargeTableWithoutBuildingIt(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	ctx := context.Background()
	store, _ := openStepTestStore(t, WithLargeTableBytes(1))
	set := fstest.MapFS{
		"migrations/0001_things.up.sql":      {Data: []byte("create table things (id integer, kind text); insert into things select i, 'kind ' || i % 7 from generate_series(1, 100) i")},
		"migrations/0002_things_kind.up.sql": {Data: markedBuildText("things_kind", "things (kind)")},
	}
	if err := store.migrate(ctx, fstest.MapFS{"migrations/0001_things.up.sql": set["migrations/0001_things.up.sql"]}); err != nil {
		t.Fatalf("migrate through 0001: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, "drop table if exists index_build_declarations"); err != nil {
		t.Fatalf("leave schema_migrations as an earlier runner left it: %v", err)
	}
	holdSnapshot(t, store)
	bounded, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	started := time.Now()
	err := store.migrate(bounded, set)
	took := time.Since(started)
	if err != nil {
		t.Fatalf("migrate the large table's marked build = %v after %v, want nil", err, took)
	}
	if took >= 2*time.Second {
		t.Errorf("migrate of the large table's marked build returned after %v, want within 2s: it waited for the build", took)
	}
	if got := recordedVersions(t, store); !slices.Equal(got, []int{1, 2}) {
		t.Errorf("schema_migrations records %v, want [1 2]", got)
	}
	if oid, valid, found := indexValidity(t, store, "things_kind"); found && valid {
		t.Errorf("things_kind is a valid index (oid %d) after the run, want none: the step built it", oid)
	}
	lines := loggedLines(records, owedByItsSize)
	if len(lines) != 1 {
		t.Fatalf("the run logged %d lines reading %q, want one", len(lines), owedByItsSize)
	}
	stepLine(t, lines[0], "0002_things_kind", "public.things_kind", "public.things")
	if got := loggedAttr(t, lines[0], "table_bytes").Int64(); got <= 1 {
		t.Errorf("the line names table_bytes %d, want things' size, above the bound of 1", got)
	}
	if got := loggedAttr(t, lines[0], "limit_bytes").Int64(); got != 1 {
		t.Errorf("the line names limit_bytes %d, want the store's bound, 1", got)
	}
	want := []declaration{{Version: 2, Schema: "public", Table: "things", Index: "things_kind", OwedSinceApplied: true}}
	if got := declarations(t, store); !slices.Equal(got, want) {
		t.Errorf("index_build_declarations holds %+v, want %+v", got, want)
	}
}

// The owable indexes leave out what retirement names and nothing else: the embedded set's hold
// issues_project_status, with its table, version and migration, and none of RetiredIndexes; a
// store that retires issues_project_status (WithRetiredIndexes) and adds a marked build of the
// retired embeddings_cosine owes neither. A set whose later migration drops a marked build's index
// through if exists, without retiring it, still owes it, since the store reads no later
// migration's SQL. The control is a rule that also leaves out a build a later migration drops,
// which fails that last case.
func TestTheOwableIndexesLeaveOutTheRetiredAlone(t *testing.T) {
	t.Parallel()
	names := func(t *testing.T, store *Store) []string {
		t.Helper()
		owable, err := store.OwableIndexes()
		if err != nil {
			t.Fatalf("OwableIndexes: %v", err)
		}
		var names []string
		for _, index := range owable {
			names = append(names, index.Schema+"."+index.Index)
		}
		return names
	}
	embedded := names(t, &Store{})
	if !slices.Contains(embedded, "public.issues_project_status") {
		t.Errorf("the embedded set's owable indexes %v do not hold public.issues_project_status", embedded)
	}
	for _, retired := range RetiredIndexes() {
		if slices.Contains(embedded, retired) {
			t.Errorf("the embedded set's owable indexes hold %s, which RetiredIndexes retires", retired)
		}
	}
	var status OwableIndex
	owable, err := (&Store{}).OwableIndexes()
	if err != nil {
		t.Fatal(err)
	}
	for _, index := range owable {
		if index.Index == "issues_project_status" {
			status = index
		}
	}
	if status.Table != "issues" || status.Version != 20261223213700 || !strings.HasPrefix(status.Migration, "20261223213700_") || status.Unique {
		t.Errorf("issues_project_status reads as %+v, want its table issues, its version 20261223213700 and its migration's name, not unique", status)
	}

	listed, _ := openStepTestStore(t,
		WithExtraMigrations(fstest.MapFS{"29991231000003_retired_cosine.up.sql": {Data: markedBuildText("embeddings_cosine", "embeddings using hnsw (embedding vector_cosine_ops) where embedding is not null")}}),
		WithRetiredIndexes("public.issues.issues_project_status"))
	held := names(t, listed)
	for _, left := range []string{"public.issues_project_status", "public.embeddings_cosine"} {
		if slices.Contains(held, left) {
			t.Errorf("the owable indexes of a store that retires embeddings_cosine and issues_project_status hold %s", left)
		}
	}
	if len(held) != len(embedded)-1 {
		t.Errorf("that store owes %d indexes, want the embedded set's %d less issues_project_status", len(held), len(embedded))
	}
	set, err := extendedMigrations(fstest.MapFS{
		"29991231000004_spelled.up.sql": {Data: markedBuildText("ib_spelled", "issues (title)")},
		"29991231000005_drop.up.sql":    {Data: []byte("drop index if exists ib_spelled")},
	})
	if err != nil {
		t.Fatal(err)
	}
	if held := names(t, &Store{storeSettings: storeSettings{storeHooks: storeHooks{migrations: set}}}); !slices.Contains(held, "public.ib_spelled") {
		t.Errorf("the owable indexes of a set that drops ib_spelled later without retiring it do not hold public.ib_spelled")
	}
}

// A version another process records between the run's recheck and the step's record is judged by
// the identity it records, as the runner judges a version recorded before its recheck
// (pgmigrate.RecheckRecorded): right after the step's build of things_kind
// (afterNonTransactionalStatement) another session records version 2 with an applied_at of its
// own. Recorded under things_kind's own identity, as on the first roll onto this build, where a
// process of the build before it records a marked build it built once it serves, it is taken as
// recorded: Migrate answers nil. Recorded under another name or another checksum, it is refused as
// the runner refuses it: Migrate answers a *pgmigrate.Refusal of version 2 after "apply migration 2:
// check migration:". In each, schema_migrations holds versions 1 and 2, version 2 as the other
// session wrote it, no declaration is written, and things_kind is valid. The controls: a step that
// fails on any unique violation of its record, whose Migrate answers SQLSTATE 23505 for its own
// identity; a step that takes every such violation as recorded, whose Migrate answers nil for the
// other two.
func TestAVersionAnotherProcessRecordsBeforeTheStepsRecordIsJudgedByItsIdentity(t *testing.T) {
	t.Parallel()
	set := fstest.MapFS{
		"migrations/0001_things.up.sql":      thingsBase["migrations/0001_things.up.sql"],
		"migrations/0002_things_kind.up.sql": {Data: markedBuildText("things_kind", "things (kind)")},
	}
	migrations, err := pgmigrate.LoadBuilt(set, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	own := migrations[1].RecordedIdentity()
	for _, row := range []struct {
		name     string
		recorded pgmigrate.Identity
		taken    bool
	}{
		{"its own identity", own, true},
		{"another name", pgmigrate.Identity{Name: "0002_other_kind.up.sql", Checksum: own.Checksum}, false},
		{"another checksum", pgmigrate.Identity{Name: own.Name, Checksum: strings.Repeat("0", 64)}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			store, _ := openStepTestStore(t)
			otherAppliedAt := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
			builds := 0
			store.afterNonTransactionalStatement = func(context.Context, *pgx.Conn) error {
				builds++
				_, err := store.Pool.Exec(ctx, "insert into schema_migrations (version, applied_at, name, checksum, applied_checksum) values (2, $1, $2, $3, $4)",
					otherAppliedAt, row.recorded.Name, row.recorded.Checksum, migrations[1].AppliedChecksum())
				return err
			}
			err := store.migrate(ctx, set)
			var refusal *pgmigrate.Refusal
			switch {
			case row.taken && err != nil:
				t.Fatalf("migrate with version 2 recorded under its own identity by another session before the step's record = %v, want nil", err)
			case !row.taken && (!errors.As(err, &refusal) || refusal.Recorded.Version != 2 || !strings.Contains(err.Error(), "apply migration 2: check migration:")):
				t.Fatalf("migrate with version 2 recorded as %s by another session before the step's record = %v; want the runner's refusal of version 2", row.recorded, err)
			}
			t.Logf("migrate answered %v", err)
			if builds != 1 {
				t.Fatalf("the step's build ran %d statements, want things_kind's alone", builds)
			}
			if got := recordedVersions(t, store); !slices.Equal(got, []int{1, 2}) {
				t.Errorf("schema_migrations records %v, want [1 2]", got)
			}
			var appliedAt time.Time
			var recorded pgmigrate.Identity
			if err := store.Pool.QueryRow(ctx, "select applied_at, name, checksum from schema_migrations where version = 2").Scan(&appliedAt, &recorded.Name, &recorded.Checksum); err != nil ||
				!appliedAt.Equal(otherAppliedAt) || recorded != row.recorded {
				t.Errorf("version 2 was applied at %v as %s (%v), want the other session's %v as %s", appliedAt, recorded, err, otherAppliedAt, row.recorded)
			}
			if got := declarations(t, store); len(got) != 0 {
				t.Errorf("index_build_declarations holds %+v, want none", got)
			}
			if _, valid, found := indexValidity(t, store, "things_kind"); !found || !valid {
				t.Errorf("things_kind found %t, valid %t; want the step's valid index", found, valid)
			}
		})
	}
}
