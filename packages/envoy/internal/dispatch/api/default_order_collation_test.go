// default_order_collation_test.go reads GET /api/v2/issues in its default order, a request's with
// no sort or with sort=status, on a database whose collation weighs punctuation last, as glibc's
// en_US does. That order breaks its last tie by the key in the database's own collation
// (issueListOrder), where the list's creation and update orders break it in byte order
// (issueKeyByteOrder). en_US and byte order disagree on keys that first differ in a dash and a
// digit: byte order puts AB-2 before AB1-1, since `-` is below every digit, and en_US, which
// compares AB2 with AB11 first, puts AB1-1 first.
package api

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// tiedKeys are the keys of issues in two projects that tie on status, rank and creation time, so
// the key alone orders them in the default order.
var tiedKeys = []string{"AB-2", "AB-8", "AB-12", "AB1-1", "AB1-2"}

// issueKeyDependents answers, in two arrays, the statements that drop each view and each trigger
// that reads issues.key, and the statements that make each again from its own definition.
// Postgres refuses to change the type of a column a view reads, or one a trigger names: graph_edges
// reads the key, and issues_search and issues_search_term_queue fire on an update of it.
const issueKeyDependents = `
	with dependency as (
		select classid, objid from pg_depend
		where refobjid = 'issues'::regclass
		  and refobjsubid = (select attnum from pg_attribute where attrelid = 'issues'::regclass and attname = 'key')
	), dependent as (
		select format('drop view %s', rewrite.ev_class::regclass) as drop_text,
		       format('create view %s as %s', rewrite.ev_class::regclass, pg_get_viewdef(rewrite.ev_class)) as create_text
		from dependency join pg_rewrite rewrite on dependency.classid = 'pg_rewrite'::regclass and rewrite.oid = dependency.objid
		union
		select format('drop trigger %I on issues', issue_trigger.tgname), pg_get_triggerdef(issue_trigger.oid)
		from dependency join pg_trigger issue_trigger on dependency.classid = 'pg_trigger'::regclass and issue_trigger.oid = dependency.objid
	)
	select coalesce(array_agg(drop_text order by drop_text), '{}') as drops, coalesce(array_agg(create_text order by drop_text), '{}') as creates
	from dependent`

// collateIssueKeysAsADeploymentDoes holds issues.key under a collation that weighs punctuation
// last, as a deployment's database does: its default collation, glibc's en_US on the measured one.
// A database whose own default already orders tiedKeys apart from byte order, a glibc en_US
// cluster's, is left as it is, so the test reads that collation itself. Any other (ICU en-US on
// the pod's test server orders tiedKeys as byte order does) has issues.key put under
// punctuation_last, the collation collatePriorityIDsAsADeploymentDoes makes, beside the priority
// ids it holds under it; that helper skips the test on a server without ICU. Each view and
// trigger over the key is dropped and made again around the change (issueKeyDependents).
// priority_tuples.from_id, which holds issue keys, takes the collation too: the listing's
// `advances` filter walks down issues.key from it (advances_spread), and Postgres refuses a
// recursive walk whose seed column is in the default collation and whose step column is in
// another. The changes run before the test's server exists, so no work of the server holds a lock
// they wait on.
func collateIssueKeysAsADeploymentDoes(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	var own []string
	if err := database.Pool.QueryRow(ctx, `select array_agg(key order by key) from unnest($1::text[]) key`, tiedKeys).Scan(&own); err != nil {
		t.Fatalf("order the tied keys in the database's default collation: %v", err)
	}
	if !slices.Equal(own, slices.Sorted(slices.Values(tiedKeys))) {
		return
	}
	collatePriorityIDsAsADeploymentDoes(t, database)
	var drops, creates []string
	if err := database.Pool.QueryRow(ctx, issueKeyDependents).Scan(&drops, &creates); err != nil {
		t.Fatalf("read the views and triggers over issues.key: %v", err)
	}
	for _, statement := range slices.Concat(drops, []string{
		`alter table issues alter column key type text collate punctuation_last`,
		`alter table priority_tuples alter column from_id type text collate punctuation_last`,
	}, creates) {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("hold issues.key under a deployment's own collation (%s): %v", statement, err)
		}
	}
}

// The default order of GET /api/v2/issues, with no sort and with sort=status, answers issues tied
// on status, rank and creation time in the order of their keys under the database's own
// collation, not in byte order, on a database that holds the key as a deployment's does, under a
// collation weighing punctuation last. The order the answers are held to is the database's own
// order of the tied keys by that column; where that order is byte order's, the lists could not
// tell the two apart, and the test fails rather than pass on them.
func TestTheDefaultIssueOrderComparesKeysInTheDatabasesCollation(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	collateIssueKeysAsADeploymentDoes(t, database)
	handler, _, _ := newTestServer(t, testServerOptions{store: database})
	createTestProject(t, handler, "AB", "AB1")
	seedExec(t, database, "the tied issues", `
		insert into issues (key, project_key, number, title, status, created_by, rank, created_at)
		select key, split_part(key, '-', 1), split_part(key, '-', 2)::int, 'Tied issue ' || key, 'todo',
		       '{"kind":"user","id":"alice"}', 'U', '2026-01-01T00:00:00Z'
		from unnest($1::text[]) key`, tiedKeys)

	var collated []string
	if err := database.Pool.QueryRow(context.Background(),
		`select array_agg(key order by key) from issues where key = any($1::text[])`, tiedKeys).Scan(&collated); err != nil {
		t.Fatalf("order the tied keys by issues.key: %v", err)
	}
	bytewise := slices.Sorted(slices.Values(tiedKeys))
	if slices.Equal(collated, bytewise) {
		t.Fatalf("issues.key's collation orders the tied keys %v, as byte order does, so no list read here can tell the database's collation from byte order", collated)
	}
	for _, target := range []string{
		"/api/v2/issues?project=AB&project=AB1",
		"/api/v2/issues?project=AB&project=AB1&sort=status",
	} {
		answer := readIssueView(t, handler, target, "alice")
		if got := summaryKeys(answer.Items); !slices.Equal(got, collated) || answer.Total != len(collated) {
			t.Errorf("GET %s answered %v of %d, want %v, the keys in issues.key's collation, not byte order's %v", target, got, answer.Total, collated, bytewise)
		}
	}
}
