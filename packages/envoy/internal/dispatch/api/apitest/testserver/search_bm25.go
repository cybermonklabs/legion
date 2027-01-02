//go:build testhooks

package testserver

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/hubtest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func PresentSearchArguments(t testing.TB, ctx context.Context, database *store.Store, parameters searchkit.SearchParameters, arguments []any) []any {
	t.Helper()
	apitest.DrainSearchItems(t, ctx, database)
	return Bm25ReadAnswered(t, ctx, database, parameters, arguments)
}

func Bm25ReadAnswered(t testing.TB, ctx context.Context, database *store.Store, parameters searchkit.SearchParameters, arguments []any) []any {
	t.Helper()
	return Bm25ReadBinding(t, ctx, database, parameters)(arguments)
}

// Bm25ReadBinding runs the bm25 read and the capped count of parameters once, and returns what binds
// them into a statement's arguments. The read takes no offset or limit of the page, so every page of
// the same search can bind the one read.
func Bm25ReadBinding(t testing.TB, ctx context.Context, database *store.Store, parameters searchkit.SearchParameters) func(arguments []any) []any {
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
	(*searchkit.SearchParametersBuiltinForTest(&parameters)) = how.Builtin
	read, err := ReadBM25ForTest(ctx, tx, parameters, searchkit.SearchStatementBound)
	if err != nil {
		t.Fatalf("run the bm25 read for %q: %v", (*searchkit.SearchParametersTextForTest(&parameters)), err)
	}
	if read, err = searchkit.CountBM25ForTest(ctx, tx, parameters, read); err != nil {
		t.Fatalf("run the capped count for %q: %v", (*searchkit.SearchParametersTextForTest(&parameters)), err)
	}
	return func(arguments []any) []any {
		return searchkit.SearchBM25StatementArgumentsForTest(arguments, read, true)
	}
}

func PresentKeywordArguments(t testing.TB, ctx context.Context, database *store.Store, parameters searchkit.SearchParameters) []any {
	t.Helper()
	return PresentSearchArguments(t, ctx, database, parameters, searchkit.SearchQueryArgumentsForTest(ctx, parameters))
}

func PresentMeaningArguments(t testing.TB, ctx context.Context, database *store.Store, parameters searchkit.SearchParameters, vector []float32, identity string) []any {
	t.Helper()
	return PresentSearchArguments(t, ctx, database, parameters, searchkit.SearchMeaningQueryArgumentsForTest(ctx, parameters, vector, identity))
}

func PresentQueueArguments(t testing.TB, ctx context.Context, served *api.ServerForTest, database *store.Store, parameters searchkit.SearchParameters, statement string, vector []float32, identity string) []any {
	t.Helper()
	arguments := PresentSearchArguments(t, ctx, database, parameters, searchkit.SearchMeaningQueryArgumentsForTest(ctx, parameters, vector, identity))
	tx, err := database.Pool.Snapshot(ctx)
	if err != nil {
		t.Fatalf("begin the meaning queue's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, strings.Join(searchkit.SearchScanSettingsForTest(*searchkit.SearchMeaningScanForTest, searchkit.SearchStatementBoundForAPI), "; ")); err != nil {
		t.Fatalf("set the meaning scan's settings: %v", err)
	}
	filled, err := store.ReadMeaningVectorsFillDone(ctx, tx)
	if err != nil {
		t.Fatalf("read whether the meaning vector fill is done: %v", err)
	}
	arms := searchkit.MeaningQueueArmsForTest(parameters, (*api.ServerDepsForTest(served)).MeaningVectorArms)
	if !filled || len(arms) == 0 {
		return arguments
	}
	queue := searchkit.ServerNewMeaningQueueForTest(served.Server, parameters, arms, searchkit.MeaningVectorReadProjectsForTest(parameters),
		searchkit.SearchParametersBoundClockForTest(parameters).Now().Add(searchkit.SearchStatementBoundForAPI), identity)
	if err := searchkit.MeaningQueueJoinForTest(queue, ctx, tx, vector); err != nil {
		t.Fatalf("run the meaning queue of %q: %v", (*searchkit.SearchParametersTextForTest(&parameters)), err)
	}
	return searchkit.SearchMeaningUnreadBoundForTest(statement, searchkit.MeaningPageBindingsForTest(arguments, queue))
}

func RequirePresentAnswer(t *testing.T, ctx context.Context, database *store.Store, parameters searchkit.SearchParameters, got, want apitest.StatementAnswer, added []string, reachableComparable bool) {
	t.Helper()
	for _, item := range got.Items {
		kind, _, _ := strings.Cut(item, "/")
		at := slices.Index(searchkit.SearchIndexedKinds[:], kind)
		if at < 0 || (*searchkit.SearchParametersKindsForTest(&parameters))&(1<<at) != 0 {
			t.Errorf("the page holds %s, of a kind the search leaves out (kinds %d)", item, (*searchkit.SearchParametersKindsForTest(&parameters)))
		}
	}
	apitest.RequireNoItemTwice(t, "the page", got.Items)
	engine, err := searchkit.ReadSearchEngine(ctx, database.Pool, (*searchkit.SearchParametersTextForTest(&parameters)))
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
		got.Items, searchkit.SearchEngineRankedForTest(&engine), searchkit.SearchEngineConditionsForTest(&engine), added).Scan(&unmatched); err != nil {
		t.Fatalf("read which hits of the page match the query: %v", err)
	}
	if len(unmatched) > 0 {
		t.Errorf("the page holds %v, which match no word of %q nor its conditions and are no issue RE9 adds", unmatched, (*searchkit.SearchParametersTextForTest(&parameters)))
	}
	switch {
	case want.Total <= searchkit.SearchTotalCapForTest && got.Total != want.Total:
		t.Errorf("total = %d, want main's %d: RE9 adds no item to the count, only to reachable", got.Total, want.Total)
	case want.Total > searchkit.SearchTotalCapForTest && (got.Total < searchkit.SearchTotalCapForTest || got.Total > want.Total):
		t.Errorf("total = %d, want the cap of %d matches and at most main's %d; RE9 adds no item to the count", got.Total, searchkit.SearchTotalCapForTest, want.Total)
	}
	if reachableComparable && got.Reachable != want.Reachable+int64(len(added)) {
		t.Errorf("reachable = %d, want main's %d plus the %d issues RE9 adds above their own documents", got.Reachable, want.Reachable, len(added))
	}
	end := int64((*searchkit.SearchParametersOffsetForTest(&parameters)) + (*searchkit.SearchParametersLimitForTest(&parameters)))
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
	return `(numnode(plainto_tsquery('english', ` + words + `)) > 0 and ` + alias + `.search @@ ` + searchkit.SearchBM25AnyWordForTest(words) + `
          or numnode(plainto_tsquery('english', ` + words + `)) = 0 and ` + must + ` <> '') and (` + must + ` = '' or ` + alias + `.search @@ ` + must + `::tsquery)`
}

func Bm25ReadOf(t testing.TB, database *store.Store, parameters searchkit.SearchParameters) (string, searchkit.SearchBM25PathForTest) {
	t.Helper()
	path := SearchPathOf(t, database, parameters)
	return Bm25ReadOn(parameters, path), path
}

func Bm25ReadOn(parameters searchkit.SearchParameters, path searchkit.SearchBM25PathForTest) string {
	read, _ := searchkit.SearchParametersBm25ReadForTest(parameters, path)
	return read
}

func SearchPathOf(t testing.TB, database *store.Store, parameters searchkit.SearchParameters) searchkit.SearchBM25PathForTest {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	engine, err := searchkit.ReadSearchEngine(ctx, tx, (*searchkit.SearchParametersTextForTest(&parameters)))
	if err != nil {
		t.Fatalf("read %q: %v", (*searchkit.SearchParametersTextForTest(&parameters)), err)
	}
	deadline := time.Now().Add(time.Minute)
	matched, err := searchkit.CountAuthorFirstForTest(ctx, tx, parameters, engine, deadline)
	if err != nil {
		t.Fatal(err)
	}
	path, err := searchkit.SearchBM25PathForForTest(ctx, tx, parameters, engine, matched, deadline)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func ExplainBM25Read(t testing.TB, ctx context.Context, database *store.Store, explain, read string, path searchkit.SearchBM25PathForTest,
	parameters searchkit.SearchParameters, settings ...string) json.RawMessage {
	t.Helper()
	apitest.DrainSearchItems(t, ctx, database)
	return ExplainBM25ReadOnCurrentItems(t, ctx, database, explain, read, path, parameters, settings...)
}

func ExplainBM25ReadOnCurrentItems(t testing.TB, ctx context.Context, database *store.Store, explain, read string, path searchkit.SearchBM25PathForTest,
	parameters searchkit.SearchParameters, settings ...string) json.RawMessage {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the bm25 read's plan transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	engine, err := searchkit.ReadSearchEngine(ctx, tx, (*searchkit.SearchParametersTextForTest(&parameters)))
	if err != nil {
		t.Fatalf("read %q: %v", (*searchkit.SearchParametersTextForTest(&parameters)), err)
	}
	for _, setting := range append([]string{searchkit.SearchBM25ReadPlanSettingsForTest}, settings...) {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	_, names := searchkit.SearchParametersBm25ReadForTest(parameters, path)
	arguments := searchkit.SearchBM25ReadArgumentsForTest(parameters, engine, names)
	if *searchkit.SearchParametersListsForTest(&parameters) == searchkit.SearchOneKeywordList {
		arguments, _, err = searchkit.KeywordListArgumentsForTest(ctx, tx, parameters, engine, path, names, nil, time.Now().Add(searchkit.SearchStatementBound))
		if err != nil {
			t.Fatalf("read the arguments of the one list for %q: %v", (*searchkit.SearchParametersTextForTest(&parameters)), err)
		}
	}
	var raw []byte
	if err := tx.QueryRow(ctx, explain+read, arguments...).Scan(&raw); err != nil {
		t.Fatalf("explain the bm25 read for %q: %v", (*searchkit.SearchParametersTextForTest(&parameters)), err)
	}
	if _, err := tx.Exec(ctx, searchkit.SearchBM25ReadPlanResetForTest); err != nil {
		t.Fatalf("%s: %v", searchkit.SearchBM25ReadPlanResetForTest, err)
	}
	return explaintest.OnePlan(t, raw)
}

func ReadBM25ForTest(ctx context.Context, tx pgx.Tx, parameters searchkit.SearchParameters, bound time.Duration) (searchkit.SearchBM25ReadForTest, error) {
	for _, setting := range searchkit.SearchParametersReadScanForTest(parameters, nil) {
		if _, err := tx.Exec(ctx, setting); err != nil {
			return searchkit.SearchBM25ReadForTest{}, err
		}
	}
	return searchkit.ReadBM25ForTest(ctx, tx, parameters, bound)
}

func StartSearchItemsWorker(t *testing.T, database *store.Store) {
	t.Helper()
	wake := hubtest.Wakes(t, database, events.SearchQueueChannel)[0]
	apitest.RunUntilStopped(t, database, func(ctx context.Context, database *store.Store) {
		search.RunSearchItemsWorker(ctx, database, wake)
	})
}
