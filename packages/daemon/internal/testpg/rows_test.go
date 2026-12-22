package testpg

import (
	"context"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/testpg/sqlcheck"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

// testdb.TableRows reads every table of a migrated clone: each table the server's own catalog
// (pg_tables) lists outside the system schemas and the tests' own schema (sqlcheck.TestSchema,
// which Main adds to the template and no migration writes) stands in the current schema, which
// TableRows lists, and TableRows reads each of them. A table it left out is one whose writes no
// test that compares two reads can see. The row helpers and their other tests are testdb's, since
// they need no schema; this one needs the daemon's, so it stays here.
//
// The fault it catches is a listing that leaves a table out (its control: TableRows' listing
// without issue_plans, which this test names as the one table missing).
func TestTableRowsReadsEveryTableOfTheDatabase(t *testing.T) {
	pool := ClonePool(t, "legion_testpg_rows_test")
	rows, err := pool.Query(context.Background(), `select schemaname || '.' || tablename from pg_tables
		where schemaname not in ('pg_catalog', 'information_schema', $1)`, sqlcheck.TestSchema)
	if err != nil {
		t.Fatalf("list the catalog's tables: %v", err)
	}
	catalog, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list the catalog's tables: %v", err)
	}
	slices.Sort(catalog)
	var schema string
	if err := pool.QueryRow(context.Background(), `select current_schema()`).Scan(&schema); err != nil {
		t.Fatalf("read the current schema: %v", err)
	}
	var read []string
	for _, table := range slices.Sorted(maps.Keys(testdb.TableRows(t, pool))) {
		read = append(read, schema+"."+table)
	}
	if !slices.Equal(read, catalog) {
		var missing []string
		for _, table := range catalog {
			if !slices.Contains(read, table) {
				missing = append(missing, table)
			}
		}
		t.Fatalf("TableRows read %d tables and the catalog lists %d; it left out %q", len(read), len(catalog), missing)
	}
}

// The PostgreSQL build job logs in as legion_test, so its default "$user", public search path
// resolves legion_test first if that schema exists. The audit log must not take that name:
// TableRows would see only the audit table, missing the giver and processed mark a plan give writes.
func TestTableRowsSeesPlanGiveWritesWithTheBuildJobSearchPath(t *testing.T) {
	ctx := t.Context()
	pool := ClonePool(t, "legion_testpg_plan_rows")
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Resolve the same names as the job even on a server where the test uses another login.
	if _, err := tx.Exec(ctx, `
		set local search_path = legion_test, public;
		insert into public.issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ('LEGION-209', 1, 1, 'owner', 'doc', 'child-architect', now());
	`); err != nil {
		t.Fatal(err)
	}

	audit := pgx.Identifier{sqlcheck.TestSchema, "base_state_writes"}.Sanitize()
	before := testdb.TableRows(t, tx)
	for _, step := range []struct {
		what, sql string
		want      []string
	}{
		{"add a plan giver", `update public.issue_plans set earlier_givers = array['root-architect']
			where issue = 'LEGION-209' and generation = 1 and version = 1`, []string{"issue_plans"}},
		{"mark the give processed", `insert into public.processed_events (source, event_id)
			values ('api', 'plan:LEGION-209:1:doc:1')`, []string{"processed_events"}},
		{"write the SQL audit log", `insert into ` + audit + ` (digest, query, mark, moved, op)
			values ('snapshot-control', 'snapshot control', '', false, 'UPDATE')`, nil},
	} {
		tag, err := tx.Exec(ctx, step.sql)
		if err != nil {
			t.Fatalf("%s: %v", step.what, err)
		}
		if tag.RowsAffected() != 1 {
			t.Fatalf("premise: %s affected %d rows, want 1", step.what, tag.RowsAffected())
		}
		after := testdb.TableRows(t, tx)
		if changed := testdb.ChangedTables(before, after); !slices.Equal(changed, step.want) {
			t.Errorf("%s changed the rows of %q, want %q", step.what, changed, step.want)
		}
		before = after
	}
}
