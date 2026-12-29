//go:build testhooks

package apitest

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/explaintest"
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

type searchItemsRead struct {
	explaintest.Node
	Cte string
}

func SearchItemsReads(tree SearchPlanTree) []searchItemsRead {
	ctes := make([]string, len(tree.Nodes))
	var reads []searchItemsRead
	for at, node := range tree.Nodes {
		switch {
		case strings.HasPrefix(node.SubplanName, "CTE "):
			ctes[at] = node.SubplanName
		case node.Parent >= 0:
			ctes[at] = ctes[node.Parent]
		}
		if node.Relation != "search_items" {
			continue
		}
		read := searchItemsRead{Node: node, Cte: ctes[at]}
		if node.Type == "Bitmap Heap Scan" {
			var indexes []string
			for _, below := range explaintest.Subtree(tree.Nodes, at) {
				if tree.Nodes[below].Type == "Bitmap Index Scan" {
					indexes = append(indexes, tree.Nodes[below].Index)
				}
			}
			read.Index = strings.Join(indexes, ", ")
			for _, child := range tree.Children[at] {
				switch tree.Nodes[child].Type {
				case "Bitmap Index Scan", "BitmapAnd", "BitmapOr":
					if throughSearchItemsSearch(tree, child) {
						read.Index = SearchItemsSearchIndex
					}
				}
			}
		}
		reads = append(reads, read)
	}
	return reads
}

func throughSearchItemsSearch(tree SearchPlanTree, at int) bool {
	inputs := tree.Children[at]
	through := func(input int) bool { return throughSearchItemsSearch(tree, input) }
	switch tree.Nodes[at].Type {
	case "Bitmap Index Scan":
		return tree.Nodes[at].Index == SearchItemsSearchIndex
	case "BitmapAnd":
		return slices.ContainsFunc(inputs, through)
	case "BitmapOr":
		return len(inputs) > 0 && !slices.ContainsFunc(inputs, func(input int) bool { return !through(input) })
	}
	return false
}

func IsStatusCommentItemRead(read searchItemsRead) bool {
	return read.Alias == "status_item" && read.Index == "search_items_pkey" &&
		(read.Type == "Index Scan" || read.Type == "Index Only Scan") &&
		strings.Contains(read.IndexCond, "kind =") && strings.Contains(read.IndexCond, "id =")
}

func RequireSearchItemsReadByKeyOrWord(t testing.TB, name string, tree SearchPlanTree) int {
	t.Helper()
	reads := SearchItemsReads(tree)
	for _, read := range reads {
		keyed := read.Index == "search_items_pkey" &&
			(read.Type == "Index Scan" || read.Type == "Index Only Scan") &&
			strings.Contains(read.IndexCond, "kind =") && strings.Contains(read.IndexCond, "id =")
		if read.Index != SearchItemsSearchIndex && !keyed {
			t.Errorf("%s reads search_items by a %s of %q under %q, want it read through search_items_pkey by a hit's kind and id, or through %s:\n%s",
				name, read.Type, read.Index, read.IndexCond, SearchItemsSearchIndex, explaintest.Outline(t, tree.Plan))
		}
	}
	return len(reads)
}

const SearchItemsSearchIndex = "search_items_search"

func RequireCountReadsTheGINIndex(t testing.TB, name string, tree SearchPlanTree) {
	t.Helper()
	gin := false
	for _, read := range SearchItemsReads(tree) {
		switch {
		case read.Index == SearchItemsSearchIndex:
			gin = true
		case IsStatusCommentItemRead(read):
		default:
			t.Errorf("%s's count reads search_items by a %s of %q under %q, want it read through %s:\n%s",
				name, read.Type, read.Index, read.IndexCond, SearchItemsSearchIndex, explaintest.Outline(t, tree.Plan))
		}
	}
	if !gin {
		t.Errorf("%s's count never reads %s, so it does not exercise the ordinary count's index:\n%s", name, SearchItemsSearchIndex, explaintest.Outline(t, tree.Plan))
	}
}
