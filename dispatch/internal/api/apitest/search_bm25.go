//go:build testhooks

package apitest

import (
	"context"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/dispatch/internal/versions"
	"github.com/cybermonklabs/legion/internal/testkit/explaintest"
	"github.com/cybermonklabs/legion/internal/testkit/testcleanup"
	"github.com/cybermonklabs/legion/internal/testkit/testpg/testdb"
)

func DrainSearchItems(t testing.TB, ctx context.Context, database *store.Store) {
	t.Helper()
	storetest.MakeVersionWords(t, database)
	if _, err := database.DrainSearchItemsQueue(ctx, versions.HeadForm); err != nil {
		t.Fatalf("drain the search items queue: %v", err)
	}
}

func DrainThenAnalyze(t testing.TB, ctx context.Context, database *store.Store, analyze string) {
	t.Helper()
	DrainSearchItems(t, ctx, database)
	if err := testdb.ExecSetupMaintenance(ctx, database.Pool, analyze); err != nil {
		t.Fatalf("%s the fixture: %v", analyze, err)
	}
}

func MainAt4975Arguments(arguments []any, meaning bool) []any {
	arguments = SearchArgumentsWithoutOrigins(arguments)
	opener := 8
	if meaning {
		opener = 11
	}
	return slices.Concat(arguments[:opener], []any{"", ""}, arguments[opener:len(arguments)-1])
}

func Re9DocumentOwners(t *testing.T, ctx context.Context, database *store.Store, items []string) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `
		select a.id::text, a.issue_key
		  from artifacts a
		  join unnest($1::text[]) as x(item) on x.item = 'document/' || a.id::text
		 where a.kind = 'doc' and a.issue_key is not null`, items)
	if err != nil {
		t.Fatalf("read the owners of the page's documents: %v", err)
	}
	defer rows.Close()
	owners := map[string]string{}
	for rows.Next() {
		var id, key string
		if err := rows.Scan(&id, &key); err != nil {
			t.Fatalf("scan a document owner: %v", err)
		}
		owners[id] = key
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the document owners: %v", err)
	}
	return owners
}

func RequireNoItemTwice(t *testing.T, what string, items []string) {
	t.Helper()
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		if seen[item] {
			t.Errorf("%s holds %s twice", what, item)
		}
		seen[item] = true
	}
}

func SearchItemsReads(tree SearchPlanTree) []explaintest.Node {
	return slices.DeleteFunc(slices.Clone(tree.Nodes), func(node explaintest.Node) bool { return node.Relation != "search_items" })
}

const SearchItemsSearchIndex = "search_items_search"

func RunUntilStopped(t *testing.T, database *store.Store, run func(context.Context, *store.Store)) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		run(ctx, database)
	}()
	stop = func() {
		cancel()
		<-stopped
	}
	testcleanup.Add(t, stop)
	return stop
}
