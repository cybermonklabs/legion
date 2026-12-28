package store_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The two migrations numbered 73. The earlier one creates the policy tables. It is an earlier form
// of this build's migration 74, which a development database may have recorded as version 73. This
// build numbers policy activation 73 and the policy tables 74, whose file also holds three more
// columns of cedar_profiles (private_kind, converted_digest and converted_content), two more checks of
// it, one more column of github_request_decisions (api_host), and two columns of policy_activations,
// the table this build's 73 makes, for the head a conversion was checked over (checked_revision and
// checked_snapshot_digest). So such a database lacks what this build's 73 makes, and no row of
// cedar_profiles or github_request_decisions can be read by this build there.
const (
	publishedSeventyThree     = "ee77112f05b608f9c3ad4a6898c6a62292c897be81c810c6ba946acc551820f3"
	publishedSeventyThreeName = "0073_cedar_policies.up.sql"
	seventyThreeName          = "0073_policy_activation.up.sql"
	earlierForm               = "testdata/0073_cedar_policies.earlier.sql"
)

// tablesOfTheChange are the tables the published migration 73 creates, whose contents must be the
// same after a refusal as before it.
var tablesOfTheChange = []string{
	"broker_schema_migrations", "policy_revisions", "policy_changes",
	"cedar_credentials", "cedar_profiles", "cedar_policies", "github_request_decisions",
}

// TestABrokerRefusesADatabaseOnTheEarlierFormOfSeventyThree requires this build, on a kept
// development database that applied the earlier form of migration 73, to refuse and to leave that
// database exactly as it was. A development database is somebody's work: it is never reset, and
// nothing of this build is applied to it.
//
// The control is the second case: the same database carried to 73 by this build's own file opens,
// so the refusal is the recorded text's and not something this test did to the database.
func TestABrokerRefusesADatabaseOnTheEarlierFormOfSeventyThree(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url := storetest.DatabaseURL(t)
	conn := connectForMigration(t, ctx, url)
	applyUpTo(t, ctx, conn, 72)
	applyEarlierSeventyThree(t, ctx, conn)
	seedPolicyRows(t, ctx, conn)
	before := contentsDigest(t, ctx, conn)

	st := openStore(t, ctx, url)
	err := st.Migrate(ctx)
	if err == nil {
		t.Fatal("this build migrated a database that recorded the earlier form of migration 73; want it refused")
	}
	for _, want := range []string{
		publishedSeventyThreeName, publishedSeventyThree, seventyThreeName, sha256OfTodaysSeventyThree(t),
		"No migration was applied and nothing in this database was changed",
		"start the build that wrote it on this database again, or give this build a database of its own",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not say %q: %v", want, err)
		}
	}
	// The runner is shared with Dispatch and tells its operators to reset the database. A
	// development database is somebody's work, so the broker's own words say none of this.
	for _, forbidden := range []string{"reset", "drop", "replaces"} {
		if strings.Contains(strings.ToLower(err.Error()), forbidden) {
			t.Errorf("the refusal says %q, which is no remedy for a database somebody keeps: %v", forbidden, err)
		}
	}
	if !pgmigrate.IsRefusal(err) {
		t.Errorf("the broker's refusal is no longer read as one by the runner: %v", err)
	}
	if after := contentsDigest(t, ctx, conn); after != before {
		t.Fatalf("the refused boot changed the database: %s before, %s after", before, after)
	}
}

// TestABrokerOpensADatabaseCarriedToSeventyThreeByThisBuild is the control: the same fixture,
// carried to 73 by this build's own file, opens. Without it a build that refused every database
// would pass the test above.
func TestABrokerOpensADatabaseCarriedToSeventyThreeByThisBuild(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url := storetest.DatabaseURL(t)
	conn := connectForMigration(t, ctx, url)
	applyUpTo(t, ctx, conn, 72)

	st := openStore(t, ctx, url)
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("this build on a database at 72 of its own files: %v", err)
	}
	var recorded string
	if err := st.Pool.QueryRow(ctx, "select checksum from broker_schema_migrations where version = 73").Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	if recorded != sha256OfTodaysSeventyThree(t) {
		t.Fatalf("version 73 is recorded as %s; want this build's own text", recorded)
	}
}

// connectForMigration opens one connection to the test database and closes it with the test.
func connectForMigration(t *testing.T, ctx context.Context, url string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.WithoutCancel(ctx)) })
	return conn
}

// applyUpTo runs this build's own migrations up to and including version, and records each one as
// the runner records it, so the database is one an older release left behind.
func applyUpTo(t *testing.T, ctx context.Context, conn *pgx.Conn, version int) {
	t.Helper()
	migrations, err := pgmigrate.LoadBuilt(store.MigrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, "create table if not exists broker_schema_migrations (version integer primary key, applied_at timestamptz not null default now(), "+pgmigrate.IdentityColumns+")"); err != nil {
		t.Fatal(err)
	}
	for _, migration := range migrations {
		if migration.Version > version {
			break
		}
		if _, err := conn.Exec(ctx, migration.SQL); err != nil {
			t.Fatalf("apply migration %s: %v", migration.Name, err)
		}
		if err := pgmigrate.Record(ctx, conn, store.VersionTable, migration); err != nil {
			t.Fatalf("record migration %s: %v", migration.Name, err)
		}
	}
}

// applyEarlierSeventyThree runs the earlier form of migration 73 and records it under its own name
// and checksum, which is what a kept development database holds.
func applyEarlierSeventyThree(t *testing.T, ctx context.Context, conn *pgx.Conn) {
	t.Helper()
	text, err := os.ReadFile(earlierForm)
	if err != nil {
		t.Fatal(err)
	}
	if got := sha256Of(string(text)); got != publishedSeventyThree {
		t.Fatalf("the earlier form under testdata has sha256 %s; want the published %s", got, publishedSeventyThree)
	}
	if _, err := conn.Exec(ctx, string(text)); err != nil {
		t.Fatalf("apply the earlier form of migration 73: %v", err)
	}
	if _, err := conn.Exec(ctx,
		"insert into broker_schema_migrations (version, name, checksum, applied_checksum) values (73, $1, $2, $2)",
		publishedSeventyThreeName, publishedSeventyThree); err != nil {
		t.Fatal(err)
	}
}

// seedPolicyRows puts one row in the policy tables, so the digest below is of a database somebody
// has worked in rather than of empty tables.
func seedPolicyRows(t *testing.T, ctx context.Context, conn *pgx.Conn) {
	t.Helper()
	for _, statement := range []string{
		`insert into policy_revisions (revision, snapshot_digest, snapshot, profile_generation, profile_file_digest, configuration_digest, descriptor_version)
			overriding system value values (1, 'seed', '{"sources":{}}'::jsonb, 1, 'file', 'configuration', 3)`,
		`insert into policy_changes (id, author, via, items, base_revision, state, applied_revision, expires_at)
			values ('00000000-0000-0000-0000-000000000073', 'broker:conversion', 'conversion', '[]'::jsonb, null, 'applied', 1, now())`,
		`insert into cedar_credentials (name, store_id, attributes, added_revision, change_id)
			values ('GITHUB_APP', 'secrets/github-app', '{"kind":"github-app"}'::jsonb, 1, '00000000-0000-0000-0000-000000000073')`,
	} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatalf("seed the policy tables: %v: %s", err, statement)
		}
	}
}

// contentsDigest is one digest of every row of tablesOfTheChange, so that a boot
// which changed any of them changes this answer. A table the earlier form did not create is read
// as absent rather than as empty, which is itself part of what must not change.
func contentsDigest(t *testing.T, ctx context.Context, conn *pgx.Conn) string {
	t.Helper()
	sum := sha256.New()
	for _, table := range tablesOfTheChange {
		rows, err := conn.Query(ctx, "select to_jsonb(t)::text from "+pgx.Identifier{table}.Sanitize()+" t order by 1")
		if err != nil {
			fmt.Fprintf(sum, "%s: unreadable: %v\n", table, err)
			continue
		}
		contents, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read %s: %v", table, err)
		}
		fmt.Fprintf(sum, "%s: %s\n", table, strings.Join(contents, "\x00"))
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// sha256OfTodaysSeventyThree is the checksum of this build's own file of version 73, read from
// the embedded migrations so that it is never a figure copied into this test.
func sha256OfTodaysSeventyThree(t *testing.T) string {
	t.Helper()
	text, err := fs.ReadFile(store.MigrationFiles, "migrations/"+seventyThreeName)
	if err != nil {
		t.Fatal(err)
	}
	return sha256Of(string(text))
}

func sha256Of(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// openStore opens the test database and closes it with the test. Opening applies no migration:
// Migrate does, and that is where a refusal is answered. A migration that it applies may wait for a
// lock until this test gives up; TestMain refuses one that states no such end.
func openStore(t *testing.T, ctx context.Context, url string) *store.Store {
	t.Helper()
	st, err := store.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	st.SetLockingDeadlineForTest(pgmigrate.DeadlineForTest(testwait.GiveUpAt(t)))
	return st
}

// filesUpTo is this build's own embedded migrations with every version above last left out, which
// is the set of an image whose files stop there. It is taken from the embedded files, never from
// a copy, so it is exactly what that image would carry.
func filesUpTo(t *testing.T, last int) fs.FS {
	t.Helper()
	entries, err := fs.ReadDir(store.MigrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	set := fstest.MapFS{}
	for _, entry := range entries {
		version, _, found := strings.Cut(entry.Name(), "_")
		number, err := strconv.Atoi(version)
		if !found || err != nil {
			t.Fatalf("the embedded migration %s has no version in its name", entry.Name())
		}
		if number > last {
			continue
		}
		text, err := fs.ReadFile(store.MigrationFiles, "migrations/"+entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		set["migrations/"+entry.Name()] = &fstest.MapFile{Data: text}
	}
	if len(set) == 0 {
		t.Fatalf("no embedded migration is at or below version %d", last)
	}
	return set
}

// TestAnImageWhoseFilesStopEarlierOpensTheRefusedDatabase holds what the guide now tells an
// operator: an image whose files stop before the version another build applied starts on that
// database, leaves its tables as they are, and reports the version it has no file for. Without
// it the sentence "give this build a database of its own, or go on with the build that wrote it"
// would rest on nobody's measurement.
func TestAnImageWhoseFilesStopEarlierOpensTheRefusedDatabase(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url := storetest.DatabaseURL(t)
	conn := connectForMigration(t, ctx, url)
	applyUpTo(t, ctx, conn, 72)
	applyEarlierSeventyThree(t, ctx, conn)
	seedPolicyRows(t, ctx, conn)
	before := contentsDigest(t, ctx, conn)

	st := openStore(t, ctx, url)
	if err := st.MigrateWith(ctx, filesUpTo(t, 72)); err != nil {
		t.Fatalf("an image whose files stop at 72 refused a database another build took to 73: %v", err)
	}
	if after := contentsDigest(t, ctx, conn); after != before {
		t.Fatalf("that image changed the database: %s before, %s after", before, after)
	}
	check, err := st.CheckVersions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(check.NoFile, 73) {
		t.Fatalf("the version check reports no file for %v; want 73 among them", check.NoFile)
	}
	if check.OK() {
		t.Error("the version check calls a database in order that holds a version this image has no file for")
	}
}
