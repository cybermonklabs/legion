//go:build testhooks

package testserver

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func presentSearchArguments(t testing.TB, ctx context.Context, database *store.Store, parameters api.SearchParametersForTest, arguments []any) []any {
	t.Helper()
	apitest.DrainSearchItems(t, ctx, database)
	return Bm25ReadAnswered(t, ctx, database, parameters, arguments)
}

func Bm25ReadAnswered(t testing.TB, ctx context.Context, database *store.Store, parameters api.SearchParametersForTest, arguments []any) []any {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the bm25 read's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	how, err := database.SearchRead(ctx, tx)
	if err != nil {
		t.Fatalf("read how the database ranks: %v", err)
	}
	(*api.SearchParametersBuiltinForTest(&parameters)) = how.Builtin
	read, err := ReadBM25ForTest(ctx, tx, parameters, api.SearchStatementBound)
	if err != nil {
		t.Fatalf("run the bm25 read for %q: %v", (*api.SearchParametersTextForTest(&parameters)), err)
	}
	if read, err = api.CountBM25ForTest(ctx, tx, parameters, read); err != nil {
		t.Fatalf("run the capped count for %q: %v", (*api.SearchParametersTextForTest(&parameters)), err)
	}
	return api.SearchBM25StatementArgumentsForTest(arguments, read, true)
}

func PresentKeywordArguments(t testing.TB, ctx context.Context, database *store.Store, parameters api.SearchParametersForTest) []any {
	t.Helper()
	return presentSearchArguments(t, ctx, database, parameters, api.SearchQueryArgumentsForTest(ctx, parameters))
}

func PresentMeaningArguments(t testing.TB, ctx context.Context, database *store.Store, parameters api.SearchParametersForTest, vector []float32, identity string) []any {
	t.Helper()
	return presentSearchArguments(t, ctx, database, parameters, api.SearchMeaningQueryArgumentsForTest(ctx, parameters, vector, identity))
}

func RequirePresentAnswer(t *testing.T, ctx context.Context, database *store.Store, parameters api.SearchParametersForTest, got, want apitest.StatementAnswer, added []string, reachableComparable bool) {
	t.Helper()
	for _, item := range got.Items {
		kind, _, _ := strings.Cut(item, "/")
		at := slices.Index(api.SearchIndexedKindsForTest[:], kind)
		if at < 0 || (*api.SearchParametersKindsForTest(&parameters))&(1<<at) != 0 {
			t.Errorf("the page holds %s, of a kind the search leaves out (kinds %d)", item, (*api.SearchParametersKindsForTest(&parameters)))
		}
	}
	apitest.RequireNoItemTwice(t, "the page", got.Items)
	engine, err := api.ReadSearchEngineForTest(ctx, database.Pool, (*api.SearchParametersTextForTest(&parameters)))
	if err != nil {
		t.Fatalf("read the query: %v", err)
	}
	added = append([]string{}, added...)
	isAdded := make(map[string]bool, len(added))
	for _, item := range added {
		isAdded[item] = true
	}
	var unmatched []string
	if err := database.Pool.QueryRow(ctx, `
		with items as (select unnest($1::text[]) as item)
		select coalesce(array_agg(i.item order by i.item), '{}')
		  from items i
		 where i.item <> all($4::text[])
		   and not exists (
		       select from search_items s
		        where s.kind || '/' || s.id = i.item
		          and `+SearchPresentMatches("s", "$2", "$3")+`)`,
		got.Items, api.SearchEngineRankedForTest(&engine), api.SearchEngineConditionsForTest(&engine), added).Scan(&unmatched); err != nil {
		t.Fatalf("read which hits of the page match the query: %v", err)
	}
	if len(unmatched) > 0 {
		t.Errorf("the page holds %v, which match no word of %q nor its conditions and are no issue RE9 adds", unmatched, (*api.SearchParametersTextForTest(&parameters)))
	}
	switch {
	case want.Total <= api.SearchTotalCapForTest && got.Total != want.Total:
		t.Errorf("total = %d, want main's %d: RE9 adds no item to the count, only to reachable", got.Total, want.Total)
	case want.Total > api.SearchTotalCapForTest && (got.Total < api.SearchTotalCapForTest || got.Total > want.Total):
		t.Errorf("total = %d, want the cap of %d matches and at most main's %d; RE9 adds no item to the count", got.Total, api.SearchTotalCapForTest, want.Total)
	}
	if reachableComparable && got.Reachable != want.Reachable+int64(len(added)) {
		t.Errorf("reachable = %d, want main's %d plus the %d issues RE9 adds above their own documents", got.Reachable, want.Reachable, len(added))
	}
	end := int64((*api.SearchParametersOffsetForTest(&parameters)) + (*api.SearchParametersLimitForTest(&parameters)))
	if got.Reachable-int64(len(added)) <= end && want.Reachable <= end {
		gotItems := make([]string, 0, len(got.Items))
		for _, item := range got.Items {
			if !isAdded[item] {
				gotItems = append(gotItems, item)
			}
		}
		slices.Sort(gotItems)
		wantItems := slices.Sorted(slices.Values(want.Items))
		if !slices.Equal(gotItems, wantItems) {
			t.Errorf("the page less its RE9 additions holds %v, want main's hits %v: both answers end on it", gotItems, wantItems)
		}
	}
	owners := apitest.Re9DocumentOwners(t, ctx, database, got.Items)
	for index, item := range got.Items {
		if !isAdded[item] || index == len(got.Items)-1 {
			continue
		}
		next := got.Items[index+1]
		key := strings.TrimPrefix(item, "issue/")
		if kind, id, _ := strings.Cut(next, "/"); kind != "document" || owners[id] != key {
			t.Errorf("RE9 added %s at %d, but the row below it is %s, not one of the issue's own documents:\n%s", item, index, next, strings.Join(got.Rows, "\n"))
		}
	}
}

func SearchPresentMatches(alias, words, must string) string {
	return `(numnode(plainto_tsquery('english', ` + words + `)) > 0 and ` + alias + `.search @@ ` + api.SearchBM25AnyWordForTest(words) + `
          or numnode(plainto_tsquery('english', ` + words + `)) = 0 and ` + must + ` <> '') and (` + must + ` = '' or ` + alias + `.search @@ ` + must + `::tsquery)`
}

func ReadBM25ForTest(ctx context.Context, tx pgx.Tx, parameters api.SearchParametersForTest, bound time.Duration) (api.SearchBM25ReadForTest, error) {
	for _, setting := range api.SearchParametersReadScanForTest(parameters, nil) {
		if _, err := tx.Exec(ctx, setting); err != nil {
			return api.SearchBM25ReadForTest{}, err
		}
	}
	return api.ReadBM25ForTest(ctx, tx, parameters, bound)
}
