package api

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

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
// at production's spread (versionSlicePlanStatistics): each is planned in a transaction begun as a
// slice's is (artifactVersionsSliceBegin), so with sequential scans off. Main's one statement,
// planned for the same ids in a transaction that leaves them on, scans the table.
func TestEveryVersionSliceReadsTheIndexUnderProductionsStatistics(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	artifacts := seedVersionSlices(t, database.Pool, "VPLN", spreadVersions)
	for _, statement := range versionSlicePlanStatistics {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("state artifact_versions' statistics (%s): %v", statement, err)
		}
	}
	ids := artifactIDs(artifacts)[:artifactVersionsSlice]
	keys := explaintest.NewIndexKeys(database.Pool)
	const index = "artifact_versions_artifact_id_number_key"
	for _, plan := range versionSlicePlans(t, ctx, database, artifactVersionsSliceBegin, ids) {
		subject := "a slice of " + plan.name
		if explaintest.SeqScansRelation(t, plan.plan, "artifact_versions") {
			t.Errorf("%s scans artifact_versions:\n%s", subject, explaintest.Outline(t, plan.plan))
		}
		keys.RequireIndexKeyed(t, plan.plan, index, subject, explaintest.CondRequired)
	}
	mains := versionSlicePlans(t, ctx, database, "begin isolation level read committed read only", ids)
	explaintest.RequireControlFails(t, "main's one statement "+mains[0].name, "the control",
		"a slice that turns sequential scans off from one that leaves them on", mains[0].plan, func(t testing.TB) {
			if explaintest.SeqScansRelation(t, mains[0].plan, "artifact_versions") {
				t.Errorf("main's one statement scans artifact_versions")
			}
		})
}

// versionSlicePlans are the custom plan of artifactVersionsStatement for ids and its generic plan,
// each read in a transaction begin opens on one connection of database.
func versionSlicePlans(t *testing.T, ctx context.Context, database *store.Store, begin string, ids []string) []struct {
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

// Each slice of a list's versions is a transaction of its own that holds its one statement: its
// begin, which carries its bound and sequential scans off (artifactVersionsSliceBegin), the
// statement, and its rollback, and nothing else, once for each slice of the list.
func TestEachVersionSliceIsATransactionOfItsOneStatement(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifacts := seedVersionSlices(t, database.Pool, "VTRP", "1")
	counter := &roundTrips{}
	traced := storetest.Traced(t, database.Pool, counter, nil)
	ctx := context.WithValue(context.Background(), countedRead{}, true)
	if _, err := readArtifactVersions(ctx, traced, artifacts); err != nil {
		t.Fatalf("read the versions in slices: %v", err)
	}
	slice := []string{artifactVersionsSliceBegin, artifactVersionsStatement, "rollback"}
	want := append(append([]string{}, slice...), slice...)
	if trips := counter.take(); !reflect.DeepEqual(trips, want) {
		t.Errorf("%d versions read in two slices sent %d round trips:\n%q\nwant each slice's begin, its statement and its rollback:\n%q",
			versionSliceCount, len(trips), trips, want)
	}
}
