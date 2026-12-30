//go:build testhooks

package apitest

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func DrainSearchItems(t testing.TB, ctx context.Context, database *store.Store) {
	t.Helper()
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
