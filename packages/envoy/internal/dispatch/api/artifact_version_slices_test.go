package api

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"reflect"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgproto3"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// versionSliceCount is how many artifacts a version slice test's issue holds: one slice's worth
// and 37 more, so readArtifactVersions reads them in two slices, the second of 37.
const versionSliceCount = artifactVersionsSlice + 37

// spreadVersions is how many versions the artifact numbered n holds where a test spreads them as
// the copy of production's database artifactVersionsSlice was measured on spreads its largest
// documents: 12 or 13, 12.2 an artifact on average.
const spreadVersions = `case n % 5 when 0 then 13 else 12 end`

// seedVersionSlices writes, straight into pool's database, a project of key project with one issue
// that holds versionSliceCount documents, the document numbered n holding the versions the SQL
// expression versions of n says, and answers the documents in the list's order, which is not the
// order of their ids. The versions are inserted number by number across every document, so each
// document's versions lie scattered over the heap.
func seedVersionSlices(t *testing.T, pool *store.Pool, project, versions string) []*model.Artifact {
	t.Helper()
	ctx := context.Background()
	const actor = `{"kind":"user","id":"alice"}`
	issue := project + "-1"
	for _, statement := range []struct {
		what, sql string
		args      []any
	}{
		{"the project", `insert into projects (key, name, default_assignee, created_at) values ($1, $1 || ' project', 'alice', now())`, []any{project}},
		{"the issue", `insert into issues (key, project_key, number, title, created_by, rank, created_at, updated_at)
			values ($1, $2, 1, 'Many documents', $3::jsonb, 'U', now(), now())`, []any{issue, project, actor}},
		{"the documents", `insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by, created_at)
			select $1, $2, 'doc-' || n, 'doc-' || n || '.md', 'doc', false, $3::jsonb, now() + make_interval(secs => n)
			from generate_series(1, $4::int) n`, []any{issue, project, actor, versionSliceCount}},
		{"the versions", `insert into artifact_versions (artifact_id, number, markdown, mime, authors, summary, named, created_at)
			select a.id, v.number, '# ' || a.slug || ' v' || v.number || E'\n', 'text/markdown', jsonb_build_array($2::jsonb),
			       'Version ' || v.number, v.number = 1, now() + make_interval(secs => v.number)
			from generate_series(1, 13) v(number)
			join (select id, slug, split_part(slug, '-', 2)::int as n from artifacts where issue_key = $1) a
			  on v.number <= ` + versions + `
			order by v.number, a.n`, []any{issue, actor}},
	} {
		if _, err := pool.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatalf("write %s of %s: %v", statement.what, project, err)
		}
	}
	rows, err := pool.Query(ctx, issueArtifactsStatement, issue)
	if err != nil {
		t.Fatalf("list %s's documents: %v", issue, err)
	}
	artifacts, err := collectArtifacts(rows)
	if err != nil {
		t.Fatalf("list %s's documents: %v", issue, err)
	}
	if len(artifacts) != versionSliceCount {
		t.Fatalf("%s lists %d documents, want %d", issue, len(artifacts), versionSliceCount)
	}
	return artifactPointers(artifacts)
}

// The versions a list reads a slice at a time (readArtifactVersions) are the versions main's one
// statement over every id answers, each artifact's in the same order: over documents of one
// version each, and over documents of 12.2 versions each scattered over the heap, each list
// read in two slices, the second of 37.
func TestTheVersionSlicesAnswerWhatOneStatementOverTheWholeListAnswers(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	for _, shape := range []struct{ project, versions string }{{"VONE", "1"}, {"VSPR", spreadVersions}} {
		artifacts := seedVersionSlices(t, database.Pool, shape.project, shape.versions)
		rows, err := database.Pool.Query(ctx, artifactVersionsStatement, artifactIDs(artifacts))
		if err != nil {
			t.Fatalf("%s: main's one statement: %v", shape.project, err)
		}
		want := map[string][]model.Version{}
		if err := scanVersionsByArtifact(rows, want); err != nil {
			t.Fatalf("%s: main's one statement: %v", shape.project, err)
		}
		got, err := readArtifactVersions(ctx, database.Pool, artifacts)
		if err != nil {
			t.Fatalf("%s: the slices: %v", shape.project, err)
		}
		wantCount, wantSum := versionsDigest(t, want)
		gotCount, gotSum := versionsDigest(t, got)
		t.Logf("%s: main's one statement answers %d versions of %d artifacts, md5 %s; the slices %d versions of %d, md5 %s",
			shape.project, wantCount, len(want), wantSum, gotCount, len(got), gotSum)
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s: the slices answer %d versions of %d artifacts (md5 %s), and main's one statement %d of %d (md5 %s)",
				shape.project, gotCount, len(got), gotSum, wantCount, len(want), wantSum)
		}
	}
}

// versionsDigest is how many versions byArtifact holds and the md5 of its JSON, whose keys
// encoding/json writes sorted.
func versionsDigest(t *testing.T, byArtifact map[string][]model.Version) (int, string) {
	t.Helper()
	count := 0
	for _, versions := range byArtifact {
		count += len(versions)
	}
	encoded, err := json.Marshal(byArtifact)
	if err != nil {
		t.Fatalf("encode the versions: %v", err)
	}
	sum := md5.Sum(encoded)
	return count, hex.EncodeToString(sum[:])
}

// versionSlicePlanLayout lays artifact_versions out as a large table lies against a slice: a
// tenth of each page filled, so a slice's rows, scattered, lie on as many pages as a scan of the
// table reads. On a test's table filled whole the planner reads even 2,500 of its 2,537 artifacts
// by the index, in the order the statement sorts by, sequential scans on or off, so main's
// statement would show nothing.
const versionSlicePlanLayout = `alter table artifact_versions set (fillfactor = 10)`

// versionSlicePlanStatistics state artifact_versions' artifact_id as spreadVersions spreads it:
// 12.2 versions an artifact, scattered over the heap. The table's own row and page counts stay
// ANALYZE's.
var versionSlicePlanStatistics = []string{
	`analyze artifact_versions`,
	`select pg_restore_attribute_stats('schemaname', 'public', 'relname', 'artifact_versions', 'attname', 'artifact_id',
	       'inherited', false, 'null_frac', 0::real, 'avg_width', 16::integer, 'n_distinct', (-1 / 12.2)::real,
	       'correlation', 0::real)`,
}

// Every slice reads artifact_versions through its (artifact_id, number) index and none scans it,
// under the custom plan for a slice's ids and under the generic plan, with the table's statistics
// at production's spread (versionSlicePlanStatistics): each planned as a slice's batch plans it,
// after its settings (artifactVersionsSliceSettings), and as the transaction that prepares the
// slice on a connection plans it (artifactVersionsSliceBegin), both with sequential scans off.
// Main's one statement, planned for the same ids in a transaction that leaves them on, scans the
// table.
func TestEveryVersionSliceReadsTheIndexUnderProductionsStatistics(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, versionSlicePlanLayout); err != nil {
		t.Fatalf("lay artifact_versions out (%s): %v", versionSlicePlanLayout, err)
	}
	artifacts := seedVersionSlices(t, database.Pool, "VPLN", spreadVersions)
	for _, statement := range versionSlicePlanStatistics {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("state artifact_versions' statistics (%s): %v", statement, err)
		}
	}
	ids := artifactIDs(artifacts)[:artifactVersionsSlice]
	keys := explaintest.NewIndexKeys(database.Pool)
	const plainBegin = "begin isolation level read committed read only"
	const index = "artifact_versions_artifact_id_number_key"
	for _, form := range []struct {
		name, begin string
		settings    bool
	}{
		{"in its batch", plainBegin, true},
		{"in the transaction that prepares it", artifactVersionsSliceBegin, false},
	} {
		for _, plan := range versionSlicePlans(t, ctx, database, form.begin, form.settings, ids) {
			subject := "a slice " + form.name + ", " + plan.name
			if explaintest.SeqScansRelation(t, plan.plan, "artifact_versions") {
				t.Errorf("%s scans artifact_versions:\n%s", subject, explaintest.Outline(t, plan.plan))
			}
			keys.RequireIndexKeyed(t, plan.plan, index, subject, explaintest.CondRequired)
		}
	}
	mains := versionSlicePlans(t, ctx, database, plainBegin, false, ids)
	explaintest.RequireControlFails(t, "main's one statement, "+mains[0].name, "the control",
		"a slice that turns sequential scans off from one that leaves them on", mains[0].plan, func(t testing.TB) {
			if explaintest.SeqScansRelation(t, mains[0].plan, "artifact_versions") {
				t.Errorf("main's one statement scans artifact_versions")
			}
		})
}

// versionSlicePlans are the custom plan of artifactVersionsStatement for ids and its generic plan,
// each read in a transaction begin opens on one connection of database, after the slice's
// settings where settings holds.
func versionSlicePlans(t *testing.T, ctx context.Context, database *store.Store, begin string, settings bool, ids []string) []struct {
	name string
	plan json.RawMessage
} {
	t.Helper()
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the plans' connection: %v", err)
	}
	defer connection.Release()
	tx, err := connection.BeginTx(ctx, pgx.TxOptions{BeginQuery: begin})
	if err != nil {
		t.Fatalf("begin the plans' transaction (%s): %v", begin, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if settings {
		bound := strconv.FormatInt(store.StatementTimeout(artifactVersionsSliceBound).Milliseconds(), 10)
		if _, err := tx.Exec(ctx, artifactVersionsSliceSettings, bound); err != nil {
			t.Fatalf("run the slice's settings: %v", err)
		}
	}
	var custom []byte
	if err := tx.QueryRow(ctx, "explain (format json) "+artifactVersionsStatement, ids).Scan(&custom); err != nil {
		t.Fatalf("explain the statement for %d ids: %v", len(ids), err)
	}
	results, err := connection.Conn().PgConn().Exec(ctx, "explain (generic_plan, format json) "+artifactVersionsStatement).ReadAll()
	if err != nil {
		t.Fatalf("explain the statement's generic plan: %v", err)
	}
	if len(results) != 1 || len(results[0].Rows) != 1 || len(results[0].Rows[0]) != 1 {
		t.Fatalf("explain the statement's generic plan answered %d results", len(results))
	}
	return []struct {
		name string
		plan json.RawMessage
	}{
		{"its ids under the custom plan", explaintest.OnePlan(t, custom)},
		{"ids under the generic plan", explaintest.OnePlan(t, results[0].Rows[0][0])},
	}
}

// versionSliceWire is what a store's one connection did on the wire: its round trips, one at the
// first read after a write, and the errors PostgreSQL answered its statements with, each an
// ErrorResponse message pgx's protocol trace (pgproto3.Frontend.Trace) writes as one line.
type versionSliceWire struct {
	trips  atomic.Int64
	errors atomic.Int64
}

func (w *versionSliceWire) Write(line []byte) (int, error) {
	if bytes.HasPrefix(line, []byte("B\tErrorResponse\t")) {
		w.errors.Add(1)
	}
	return len(line), nil
}

// versionSliceWireConn is a connection's net.Conn, counting its round trips into watch.
type versionSliceWireConn struct {
	net.Conn
	watch *versionSliceWire
	wrote atomic.Bool
}

func (c *versionSliceWireConn) Write(b []byte) (int, error) {
	c.wrote.Store(true)
	return c.Conn.Write(b)
}

func (c *versionSliceWireConn) Read(b []byte) (int, error) {
	if c.wrote.Swap(false) {
		c.watch.trips.Add(1)
	}
	return c.Conn.Read(b)
}

// versionSliceWireStore is a store on database's database of one connection, which the answered
// watch watches (versionSliceWire) and tracer traces. Its pool never pings the connection before it
// hands it out, which pgxpool does by default to one idle past a second, so a count is the read's
// own.
func versionSliceWireStore(t *testing.T, database *store.Store, tracer pgx.QueryTracer) (*store.Store, *versionSliceWire) {
	t.Helper()
	watch := &versionSliceWire{}
	counted := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		config.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return false }
		config.ConnConfig.Tracer = tracer
		dial := config.ConnConfig.DialFunc
		config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := dial(ctx, network, address)
			if err != nil {
				return nil, err
			}
			return &versionSliceWireConn{Conn: conn, watch: watch}, nil
		}
		build := config.ConnConfig.BuildFrontend
		config.ConnConfig.BuildFrontend = func(r io.Reader, w io.Writer) *pgproto3.Frontend {
			frontend := build(r, w)
			frontend.Trace(watch, pgproto3.TracerOptions{SuppressTimestamps: true})
			return frontend
		}
	})
	return counted, watch
}

// A list's versions cost one round trip a slice on a connection that has read them before: each
// slice's settings and its statement, sent by the names the connection's first slice prepared them
// under, in one batch, their own implicit transaction, which holds nothing else. On a connection
// that has prepared nothing, the first slice sends no batch that names a statement it lacks, so
// PostgreSQL answers no error; it prepares them in its transaction, and the list's next slice is
// one batch.
func TestEachVersionSliceIsOneRoundTripOnAConnectionThatReadBefore(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifacts := seedVersionSlices(t, database.Pool, "VTRP", "1")
	counter := &roundTrips{}
	single, watch := versionSliceWireStore(t, database, counter)
	ctx := context.WithValue(context.Background(), countedRead{}, true)
	if _, err := readArtifactVersions(ctx, single.Pool, artifacts); err != nil {
		t.Fatalf("the first read of the versions: %v", err)
	}
	if drawn := watch.errors.Load(); drawn != 0 {
		t.Errorf("the first read of the versions drew %d errors from PostgreSQL, want none", drawn)
	}
	counter.takeBatched()
	before := watch.trips.Load()
	read, err := readArtifactVersions(ctx, single.Pool, artifacts)
	trips := watch.trips.Load() - before
	if err != nil || len(read) != versionSliceCount {
		t.Fatalf("the second read of the versions = %d artifacts' versions, %v; want %d", len(read), err, versionSliceCount)
	}
	sent, batched := counter.takeBatched()
	slice := []string{artifactVersionsSliceSettingsStatement, artifactVersionsSliceStatement}
	if trips != 2 || len(sent) != 2 || !reflect.DeepEqual(batched, append(slices.Clone(slice), slice...)) {
		t.Errorf("the second read of %d artifacts' versions, two slices, made %d round trips sending %q with %q; want one batch of %q for each slice",
			versionSliceCount, trips, sent, batched, slice)
	}
}

// A slice on a connection that has read before ends at its bound in its one round trip: while
// another transaction holds artifact_versions ACCESS EXCLUSIVE, the statement waits for the table
// as it binds, after the batch's settings have run, and PostgreSQL ends it at the bound with
// 57014, before the client's deadline.
//
//nolint:paralleltest // it holds a wall-clock bound: PostgreSQL's answer at 4 s before the client's at 4.5 s.
func TestAVersionSliceEndsAtItsBoundInItsOneRoundTrip(t *testing.T) {
	database := storetest.Open(t)
	artifacts := seedVersionSlices(t, database.Pool, "VBND", "1")[:1]
	single, watch := versionSliceWireStore(t, database, nil)
	ctx := context.Background()
	if _, err := readArtifactVersions(ctx, single.Pool, artifacts); err != nil {
		t.Fatalf("the connection's first read of the versions: %v", err)
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `lock table artifact_versions in access exclusive mode`); err != nil {
		t.Fatalf("hold artifact_versions: %v", err)
	}
	caller, cancel := context.WithTimeout(ctx, 7*time.Second)
	defer cancel()
	before, started := watch.trips.Load(), time.Now()
	_, err = readArtifactVersions(caller, single.Pool, artifacts)
	elapsed, trips := time.Since(started), watch.trips.Load()-before
	if store.ReadSQLState(err).Code() != "57014" || elapsed >= artifactVersionsSliceDeadline || trips != 1 {
		t.Fatalf("the slice beside the held table answered after %s in %d round trips with %v; want PostgreSQL to end it at its %s bound with 57014, before the client's %s deadline, in one round trip",
			elapsed, trips, err, artifactVersionsSliceBound, artifactVersionsSliceDeadline)
	}
}
