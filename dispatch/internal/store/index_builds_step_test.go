package store

import (
	"context"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/internal/testkit/logtest"
	"github.com/cybermonklabs/legion/internal/testkit/testpg/testdb"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

const (
	builtInTheStep  = "dispatch: built an index in the step"
	owedByItsSize   = "dispatch: recorded an index build on a large table as owed; the background job builds it"
	owedByTheBudget = "dispatch: the step's index build budget is spent; recorded the index build as owed"
	owedByALeftover = "dispatch: recorded an index build as owed: an invalid index of its name stands; the background job drops it and builds it"
)

func markedBuildText(index, on string) []byte {
	return []byte("-- pgmigrate:non-transactional\ncreate index concurrently if not exists " + index + " on " + on + ";")
}

type declaration struct {
	Version          int64
	Schema           string
	Table            string
	Index            string
	OwedSinceApplied bool
}

func declarations(t *testing.T, store *Store) []declaration {
	t.Helper()
	rows, err := store.Pool.Query(context.Background(), `select d.version, d.schema, d.table_name, d.index_name,
			coalesce(d.owed_since = (select m.applied_at from schema_migrations m where m.version = d.version), false)
		from index_build_declarations d order by d.index_name`)
	if err != nil {
		t.Fatalf("read index_build_declarations: %v", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[declaration])
	if err != nil {
		t.Fatalf("read index_build_declarations: %v", err)
	}
	return found
}

func stepLine(t *testing.T, record slog.Record, migration, index, table string) {
	t.Helper()
	if got := loggedAttr(t, record, "migration").String(); !strings.HasPrefix(got, migration) {
		t.Errorf("the line %q names the migration %q; want %s", record.Message, got, migration)
	}
	if got := loggedAttr(t, record, "index").String(); got != index {
		t.Errorf("the line %q names the index %q; want %q", record.Message, got, index)
	}
	if got := loggedAttr(t, record, "table").String(); got != table {
		t.Errorf("the line %q names the table %q; want %q", record.Message, got, table)
	}
}

// A marked build of a table at or below the default bound is built in the step, and the step logs
// its built line, naming the index, its table and the time it took. Its row is declared too. The
// control is the runner before the change, which builds the index and logs no line.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the step's line.
func TestTheStepBuildsAMarkedBuildOnASmallTable(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	ctx := context.Background()
	store, _ := openStepTestStore(t)
	set := fstest.MapFS{
		"migrations/0001_things.up.sql":      thingsBase["migrations/0001_things.up.sql"],
		"migrations/0002_things_kind.up.sql": {Data: markedBuildText("things_kind", "things (kind)")},
	}
	if err := store.migrate(ctx, set); err != nil {
		t.Fatalf("migrate the small table's marked build: %v", err)
	}
	if _, valid, found := indexValidity(t, store, "things_kind"); !found || !valid {
		t.Errorf("things_kind found %t, valid %t after the run; want a valid index", found, valid)
	}
	lines := loggedLines(records, builtInTheStep)
	if len(lines) != 1 {
		t.Fatalf("the run logged %d lines reading %q, want one", len(lines), builtInTheStep)
	}
	stepLine(t, lines[0], "0002_things_kind", "public.things_kind", "public.things")
	if took := loggedAttr(t, lines[0], "took").Duration(); took <= 0 {
		t.Errorf("the built line names took %v, want the build's time", took)
	}
	want := []declaration{{Version: 2, Schema: "public", Table: "things", Index: "things_kind", OwedSinceApplied: true}}
	if got := declarations(t, store); !slices.Equal(got, want) {
		t.Errorf("index_build_declarations holds %+v, want %+v", got, want)
	}
}

// A run's statement that waits for a relation lock the background job's build holds cancels that
// build: S, a session of the job's application_name that holds OwedIndexLockKey, as the job's
// session does, builds an index of t and waits for H's snapshot, holding SHARE UPDATE EXCLUSIVE on
// t, and the run's alter table t add column d int waits for it at its first lock. The run's lock
// watch gives way to S (pgmigrate.Locking.GiveWayTo and GiveWayKeys, IndexBuildApplication and
// OwedIndexLockKey among the run's keys), so Migrate returns nil within 5 s and S's statement
// fails with 57014. The control is a run whose Locking gives way to nobody, whose first lock times
// out at each attempt behind S until the test's bound ends the run.
//
//nolint:paralleltest // it holds Migrate to 5 s of wall time.
func TestAJobsBuildGivesWayToTheStepThatAltersItsTable(t *testing.T) {
	ctx := context.Background()
	store, _ := openStepTestStore(t)
	tables := fstest.MapFS{"migrations/0001_t.up.sql": {Data: []byte("create table t (id integer)")}}
	if err := store.migrate(ctx, tables); err != nil {
		t.Fatalf("migrate through 0001: %v", err)
	}
	holdSnapshot(t, store)
	job := connectWithTheJobsKey(t, store, IndexBuildApplication)
	built := startStatement(t, job, store, "create index concurrently t_job on t (id)")
	waitForInvalidIndex(t, store, "t_job")
	set := fstest.MapFS{
		"migrations/0001_t.up.sql": tables["migrations/0001_t.up.sql"],
		"migrations/0002_d.up.sql": {Data: []byte("alter table t add column d int")},
	}
	bounded, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	started := time.Now()
	err := store.migrate(bounded, set)
	took := time.Since(started)
	if err != nil {
		t.Fatalf("migrate of the alter behind S = %v after %v, want nil", err, took)
	}
	if took >= 5*time.Second {
		t.Errorf("migrate of the alter behind S returned after %v, want within 5s", took)
	}
	if err := testwait.Receive(t, "S's build to end", built); !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.Errorf("S's build returned %v, want SQLSTATE 57014: the run's watch cancels it", err)
	}
}

func TestAMigrationFromEmptyDeclaresNoIndexItsSetRetires(t *testing.T) {
	t.Parallel()
	store := openEmptyTestStore(t)
	if err := store.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate the embedded set from empty: %v", err)
	}
	for _, row := range declarations(t, store) {
		if IndexRetired(row.Schema + "." + row.Index) {
			t.Errorf("index_build_declarations holds %+v, whose index RetiredIndexes retires", row)
		}
		if row.Index == "graph_tuples_current_in" {
			t.Errorf("index_build_declarations holds %+v, whose build the baseline covers", row)
		}
	}
}

// The step names a marked build's table as its statement does, through the session's search_path:
// with search_path public,ib_other and t only in ib_other, the statement's unqualified t is
// ib_other.t, while the owed set names public.t. Migrate refuses the migration, naming both, with
// its version not recorded and no t_k built. The control is a step that reads public.t's size,
// none, and builds t_k on ib_other.t.
func TestTheStepRefusesABuildWhoseTableResolvesOutsideItsSchema(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, _ := openStepTestStore(t)
	if _, err := database.Pool.Exec(ctx, "create schema ib_other; create table ib_other.t (k integer)"); err != nil {
		t.Fatal(err)
	}
	store := openWithSearchPath(t, database, "public,ib_other")
	err := store.migrate(ctx, fstest.MapFS{"migrations/0001_t_k.up.sql": {Data: markedBuildText("t_k", "t (k)")}})
	if err == nil || !strings.Contains(err.Error(), "ib_other.t") || !strings.Contains(err.Error(), "public.t") {
		t.Fatalf("migrate of a marked build of t, which the session resolves to ib_other.t = %v; want the refusal naming ib_other.t and public.t", err)
	}
	t.Logf("the refusal: %v", err)
	if got := recordedVersions(t, store); len(got) != 0 {
		t.Errorf("schema_migrations records %v, want none", got)
	}
	if oid, _, found := indexValidity(t, store, "t_k"); found {
		t.Errorf("t_k stands (oid %d), want no build", oid)
	}
}

func openWithSearchPath(t *testing.T, database *Store, path string) *Store {
	t.Helper()
	parsed, err := url.Parse(database.Pool.Config().ConnString())
	if err != nil {
		t.Fatalf("parse the test database's URL: %v", err)
	}
	store, err := Open(context.Background(), testdb.DatabaseURL(*parsed, strings.TrimPrefix(parsed.Path, "/"), "search_path="+url.PathEscape(path)))
	if err != nil {
		t.Fatalf("open a store whose connections name search_path %s: %v", path, err)
	}
	t.Cleanup(store.Pool.Close)
	return withTestDeadline(t, store)
}
