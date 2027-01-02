//go:build testhooks

package issuelists_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/issuestest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/issues/issuekit"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

// The indexes of issues in a listing's order, each in one form for every project and in one for a
// single project. The /api/v2 page by status reads its keys through the pair of migrations
// 20270101174000_issues_status_list_order and 20270101174001_issues_project_status_list_order, and so
// does the key statement of a continued list: their last key column is key in the C collation, in
// which a page is cut. The list of /api/v1 reads in the order of the pair of migrations
// 20261204123440_issues_list_order and 20261204123441_issues_project_list_order, which hold key in the
// database's collation: to the planner that is another order. The planner reads a page through an index only where the index's key is the
// statement's order, so each index's key columns, as PostgreSQL deparses them (pg_get_indexdef),
// are compared with the order the listing writes: the `case` issueStatusCase holds,
// deparsed from an index of the test's own (deparsedIssueStatusCase), then rank, created_at and
// key, with project_key first in the project's index. A status added to model.IssueStatuses
// without a migration that builds the indexes again fails here, naming each index, rather than
// turning the page into a sort of every issue. Each index's include columns are the ones that,
// with its key, let a read of the keys answer project_key and status from the index alone, and
// parent_key too, which the Board's roots= reads on both routes; each key column is ascending
// with nulls last, as the listing reads it; neither index has a predicate;
// and no column an index covers, in its key, its expression or its include columns (pg_depend), is
// one the append writes. The two indexes of the order by creation time hold created_at, then key in the
// C collation, and include no column.
func TestTheListOrderIndexesHoldTheListOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	statusCase := deparsedIssueStatusCase(t, database)
	for _, want := range []struct {
		index      string
		keys       []string
		include    []string
		keyInBytes bool
	}{
		{"issues_list_order", []string{statusCase, "rank", "created_at", "key"}, []string{"project_key", "status", "parent_key"}, false},
		{"issues_project_list_order", []string{"project_key", statusCase, "rank", "created_at", "key"}, []string{"status", "parent_key"}, false},
		{"issues_status_list_order", []string{statusCase, "rank", "created_at", "key"}, []string{"project_key", "status", "parent_key"}, true},
		{"issues_project_status_list_order", []string{"project_key", statusCase, "rank", "created_at", "key"}, []string{"status", "parent_key"}, true},
		{"issues_created_order", []string{"created_at", "key"}, nil, true},
		{"issues_project_created_order", []string{"project_key", "created_at", "key"}, nil, true},
	} {
		t.Run(want.index, func(t *testing.T) {
			var (
				table, method, definition string
				keyCount, columnCount     int
				options                   []int16
				predicated                bool
			)
			err := database.Pool.QueryRow(ctx, `
				select x.indrelid::regclass::text, am.amname::text, pg_get_indexdef(x.indexrelid),
				       x.indnkeyatts, x.indnatts, x.indoption::int2[], x.indpred is not null
				  from pg_index x join pg_class c on c.oid = x.indexrelid join pg_am am on am.oid = c.relam
				 where x.indexrelid = to_regclass($1)`, want.index).
				Scan(&table, &method, &definition, &keyCount, &columnCount, &options, &predicated)
			if errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("the migrated database holds no index %s", want.index)
			}
			if err != nil {
				t.Fatalf("read the definition of %s: %v", want.index, err)
			}
			if table != "issues" || method != "btree" {
				t.Errorf("%s is a %s index on %s, want a btree on issues: %s", want.index, method, table, definition)
			}
			if predicated {
				t.Errorf("%s has a predicate, want none, since the page reads every issue its filters keep: %s", want.index, definition)
			}
			if slices.ContainsFunc(options, func(option int16) bool { return option != 0 }) {
				t.Errorf("%s orders a key column descending or nulls first (indoption %v), want each ascending with nulls last, as issueListOrder reads them: %s", want.index, options, definition)
			}
			rows, err := database.Pool.Query(ctx, `select pg_get_indexdef($1::regclass, n, true) from generate_series(1, $2::int) n order by n`, want.index, columnCount)
			if err != nil {
				t.Fatalf("read the columns of %s: %v", want.index, err)
			}
			columns, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatalf("read the columns of %s: %v", want.index, err)
			}
			if keys := columns[:keyCount]; !slices.Equal(keys, want.keys) {
				t.Errorf("%s's key columns are\n%s\nwant\n%s\nthe `case` issueStatusCase holds from model.IssueStatuses, then rank, created_at and key: a status added to model.IssueStatuses needs a migration that builds %s again",
					want.index, strings.Join(keys, ", "), strings.Join(want.keys, ", "), want.index)
			}
			if got := strings.Contains(definition, `key COLLATE "C"`); got != want.keyInBytes {
				t.Errorf("%s holds its keys in the C collation: %t, want %t, as the lists that read through it end their order: %s", want.index, got, want.keyInBytes, definition)
			}
			if include := columns[keyCount:]; !slices.Equal(include, want.include) {
				t.Errorf("%s's include columns are (%s), want (%s): with them a read of the keys answers the reader's access clause, a status filter and the Board's roots= from the index alone",
					want.index, strings.Join(include, ", "), strings.Join(want.include, ", "))
			}
			for _, column := range issuestest.IndexCoveredColumns(t, database.Pool, want.index) {
				if slices.Contains(issuestest.AppendWrittenIssueColumns, column) {
					t.Errorf("%s covers %s, which the event append's update of issues writes (QueueAppendWithLogins), so every append would write an entry into it where the update can now be heap-only: %s", want.index, column, definition)
				}
			}
		})
	}
}

func deparsedIssueStatusCase(t *testing.T, database *store.Store) string {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, statement := range []string{
		`create temporary table i (like issues)`,
		`create index list_order_status_case on i ((` + issuekit.IssueStatusCaseForTest + `))`,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	var deparsed string
	if err := tx.QueryRow(ctx, `select pg_get_indexdef('list_order_status_case'::regclass, 1, true)`).Scan(&deparsed); err != nil {
		t.Fatalf("deparse the expression issueStatusCase holds: %v", err)
	}
	return deparsed
}

func TestTheListOrdersByCloseAndPutsAnOpenIssueLast(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	keys := apitest.CreateListedIssues(t, handler, "LEG", 5)
	tiedLow, last, first, tiedHigh, open := keys[0], keys[1], keys[2], keys[3], keys[4]
	for _, closed := range []struct {
		key    string
		minute int
	}{{last, 30}, {tiedHigh, 20}, {first, 10}, {tiedLow, 20}} {
		apitest.CloseIssueAt(t, handler, database, closed.key, apitest.At(closed.minute))
	}
	for _, order := range []struct {
		sort string
		want []string
	}{
		{"-closed_at", []string{last, tiedHigh, tiedLow, first, open}},
		{"closed_at", []string{first, tiedLow, tiedHigh, last, open}},
	} {
		for _, list := range []string{"/api/v2/issues?project=LEG", "/api/v2/projects/LEG/issues"} {
			target := apitest.WithQuery(list, "limit=2&sort="+order.sort)
			if walk := walkContinuedList(t, signedInAs(handler, "alice"), target+"&continuation=true", nil); !slices.Equal(walk.keys(), order.want) {
				t.Errorf("%s&continuation=true walks %v, want %v", target, walk.keys(), order.want)
			}
			var paged []string
			for _, offset := range []string{"0", "2", "4"} {
				page := apitest.DecodeV2IssueListPage(t, signedInAs(handler, "alice")(t, target+"&offset="+offset))
				paged = append(paged, pageKeys(page)...)
				if page.Total == nil || *page.Total != len(order.want) {
					t.Errorf("%s&offset=%s answers the total %v, want %d", target, offset, page.Total, len(order.want))
				}
			}
			if !slices.Equal(paged, order.want) {
				t.Errorf("%s pages %v, want %v", target, paged, order.want)
			}
			var followed []string
			for next := &target; next != nil && len(followed) < 10; {
				page := apitest.DecodeV2IssueListPage(t, signedInAs(handler, "alice")(t, *next))
				followed, next = append(followed, pageKeys(page)...), page.Next
			}
			if !slices.Equal(followed, order.want) {
				t.Errorf("%s and its next pages list %v, want %v", target, followed, order.want)
			}
		}
	}
}
