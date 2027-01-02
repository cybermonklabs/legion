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
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/hubtest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func PresentSearchArguments(t testing.TB, ctx context.Context, database *store.Store, parameters core.SearchParametersForTest, arguments []any) []any {
	t.Helper()
	apitest.DrainSearchItems(t, ctx, database)
	return Bm25ReadAnswered(t, ctx, database, parameters, arguments)
}

func Bm25ReadAnswered(t testing.TB, ctx context.Context, database *store.Store, parameters core.SearchParametersForTest, arguments []any) []any {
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
	(*core.SearchParametersBuiltinForTest(&parameters)) = how.Builtin
	read, err := ReadBM25ForTest(ctx, tx, parameters, core.SearchStatementBound)
	if err != nil {
		t.Fatalf("run the bm25 read for %q: %v", (*core.SearchParametersTextForTest(&parameters)), err)
	}
	if read, err = core.CountBM25ForTest(ctx, tx, parameters, read); err != nil {
		t.Fatalf("run the capped count for %q: %v", (*core.SearchParametersTextForTest(&parameters)), err)
	}
	return core.SearchBM25StatementArgumentsForTest(arguments, read, true)
}

func PresentKeywordArguments(t testing.TB, ctx context.Context, database *store.Store, parameters core.SearchParametersForTest) []any {
	t.Helper()
	return PresentSearchArguments(t, ctx, database, parameters, core.SearchQueryArgumentsForTest(ctx, parameters))
}

func PresentMeaningArguments(t testing.TB, ctx context.Context, database *store.Store, parameters core.SearchParametersForTest, vector []float32, identity string) []any {
	t.Helper()
	return PresentSearchArguments(t, ctx, database, parameters, core.SearchMeaningQueryArgumentsForTest(ctx, parameters, vector, identity))
}

func PresentQueueArguments(t testing.TB, ctx context.Context, served *api.ServerForTest, database *store.Store, parameters core.SearchParameters, statement string, vector []float32, identity string) []any {
	t.Helper()
	arguments := PresentSearchArguments(t, ctx, database, parameters, core.SearchMeaningQueryArgumentsForTest(ctx, parameters, vector, identity))
	tx, err := database.Pool.BeginTx(ctx, core.PresentSearchTxForTest)
	if err != nil {
		t.Fatalf("begin the meaning queue's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, strings.Join(core.SearchScanSettingsForTest(*core.SearchMeaningScanForTest, core.SearchStatementBoundForAPI), "; ")); err != nil {
		t.Fatalf("set the meaning scan's settings: %v", err)
	}
	filled, err := store.ReadMeaningVectorsFillDone(ctx, tx)
	if err != nil {
		t.Fatalf("read whether the meaning vector fill is done: %v", err)
	}
	arms := core.MeaningQueueArmsForTest(parameters, (*api.ServerDepsForTest(served)).MeaningVectorArms)
	if !filled || len(arms) == 0 {
		return arguments
	}
	queue := core.ServerNewMeaningQueueForTest(served.Server, parameters, arms, core.MeaningVectorReadProjectsForTest(parameters),
		core.SearchParametersBoundClockForTest(parameters).Now().Add(core.SearchStatementBoundForAPI), identity, nil)
	if err := core.MeaningQueueJoinForTest(queue, ctx, tx, vector); err != nil {
		t.Fatalf("run the meaning queue of %q: %v", (*core.SearchParametersTextForTest(&parameters)), err)
	}
	return core.SearchMeaningUnreadBoundForTest(statement, core.MeaningPageBindingsForTest(arguments, queue))
}

func RequirePresentAnswer(t *testing.T, ctx context.Context, database *store.Store, parameters core.SearchParametersForTest, got, want apitest.StatementAnswer, added []string, reachableComparable bool) {
	t.Helper()
	for _, item := range got.Items {
		kind, _, _ := strings.Cut(item, "/")
		at := slices.Index(core.SearchIndexedKindsForTest[:], kind)
		if at < 0 || (*core.SearchParametersKindsForTest(&parameters))&(1<<at) != 0 {
			t.Errorf("the page holds %s, of a kind the search leaves out (kinds %d)", item, (*core.SearchParametersKindsForTest(&parameters)))
		}
	}
	apitest.RequireNoItemTwice(t, "the page", got.Items)
	engine, err := core.ReadSearchEngineForTest(ctx, database.Pool, (*core.SearchParametersTextForTest(&parameters)))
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
		got.Items, core.SearchEngineRankedForTest(&engine), core.SearchEngineConditionsForTest(&engine), added).Scan(&unmatched); err != nil {
		t.Fatalf("read which hits of the page match the query: %v", err)
	}
	if len(unmatched) > 0 {
		t.Errorf("the page holds %v, which match no word of %q nor its conditions and are no issue RE9 adds", unmatched, (*core.SearchParametersTextForTest(&parameters)))
	}
	switch {
	case want.Total <= core.SearchTotalCapForTest && got.Total != want.Total:
		t.Errorf("total = %d, want main's %d: RE9 adds no item to the count, only to reachable", got.Total, want.Total)
	case want.Total > core.SearchTotalCapForTest && (got.Total < core.SearchTotalCapForTest || got.Total > want.Total):
		t.Errorf("total = %d, want the cap of %d matches and at most main's %d; RE9 adds no item to the count", got.Total, core.SearchTotalCapForTest, want.Total)
	}
	if reachableComparable && got.Reachable != want.Reachable+int64(len(added)) {
		t.Errorf("reachable = %d, want main's %d plus the %d issues RE9 adds above their own documents", got.Reachable, want.Reachable, len(added))
	}
	end := int64((*core.SearchParametersOffsetForTest(&parameters)) + (*core.SearchParametersLimitForTest(&parameters)))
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
	return `(numnode(plainto_tsquery('english', ` + words + `)) > 0 and ` + alias + `.search @@ ` + core.SearchBM25AnyWordForTest(words) + `
          or numnode(plainto_tsquery('english', ` + words + `)) = 0 and ` + must + ` <> '') and (` + must + ` = '' or ` + alias + `.search @@ ` + must + `::tsquery)`
}

func Bm25ReadOf(t testing.TB, database *store.Store, parameters core.SearchParametersForTest) (string, core.SearchBM25PathForTest) {
	t.Helper()
	path := SearchPathOf(t, database, parameters)
	return Bm25ReadOn(parameters, path), path
}

func Bm25ReadOn(parameters core.SearchParametersForTest, path core.SearchBM25PathForTest) string {
	read, _ := core.SearchParametersBm25ReadForTest(parameters, path)
	return read
}

func SearchPathOf(t testing.TB, database *store.Store, parameters core.SearchParametersForTest) core.SearchBM25PathForTest {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	engine, err := core.ReadSearchEngineForTest(ctx, tx, (*core.SearchParametersTextForTest(&parameters)))
	if err != nil {
		t.Fatalf("read %q: %v", (*core.SearchParametersTextForTest(&parameters)), err)
	}
	matched, err := core.CountAuthorFirstForTest(ctx, tx, parameters, engine, time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	path, err := core.SearchBM25PathForForTest(ctx, tx, parameters, engine, matched, time.Now().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func ExplainBM25Read(t testing.TB, ctx context.Context, database *store.Store, explain, read string, path core.SearchBM25PathForTest,
	parameters core.SearchParametersForTest, settings ...string) json.RawMessage {
	t.Helper()
	apitest.DrainSearchItems(t, ctx, database)
	return ExplainBM25ReadOnCurrentItems(t, ctx, database, explain, read, path, parameters, settings...)
}

func ExplainBM25ReadOnCurrentItems(t testing.TB, ctx context.Context, database *store.Store, explain, read string, path core.SearchBM25PathForTest,
	parameters core.SearchParametersForTest, settings ...string) json.RawMessage {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the bm25 read's plan transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	engine, err := core.ReadSearchEngineForTest(ctx, tx, (*core.SearchParametersTextForTest(&parameters)))
	if err != nil {
		t.Fatalf("read %q: %v", (*core.SearchParametersTextForTest(&parameters)), err)
	}
	for _, setting := range append([]string{core.SearchBM25ReadPlanSettingsForTest}, settings...) {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	_, names := core.SearchParametersBm25ReadForTest(parameters, path)
	arguments := core.SearchBM25ReadArgumentsForTest(parameters, engine, names)
	if *core.SearchParametersListsForTest(&parameters) == core.SearchOneKeywordListForTest {
		arguments, _, err = core.KeywordListArgumentsForTest(ctx, tx, parameters, engine, path, names, nil, time.Now().Add(core.SearchStatementBound))
		if err != nil {
			t.Fatalf("read the arguments of the one list for %q: %v", (*core.SearchParametersTextForTest(&parameters)), err)
		}
	}
	var raw []byte
	if err := tx.QueryRow(ctx, explain+read, arguments...).Scan(&raw); err != nil {
		t.Fatalf("explain the bm25 read for %q: %v", (*core.SearchParametersTextForTest(&parameters)), err)
	}
	if _, err := tx.Exec(ctx, core.SearchBM25ReadPlanResetForTest); err != nil {
		t.Fatalf("%s: %v", core.SearchBM25ReadPlanResetForTest, err)
	}
	return explaintest.OnePlan(t, raw)
}

func ReadBM25ForTest(ctx context.Context, tx pgx.Tx, parameters core.SearchParametersForTest, bound time.Duration) (core.SearchBM25ReadForTest, error) {
	for _, setting := range core.SearchParametersReadScanForTest(parameters, nil) {
		if _, err := tx.Exec(ctx, setting); err != nil {
			return core.SearchBM25ReadForTest{}, err
		}
	}
	return core.ReadBM25ForTest(ctx, tx, parameters, bound)
}

func StartSearchItemsWorker(t *testing.T, database *store.Store) {
	t.Helper()
	wake := hubtest.Wakes(t, database, events.EventsChannel)[0]
	apitest.RunUntilStopped(t, database, func(ctx context.Context, database *store.Store) {
		api.RunSearchItemsWorker(ctx, database, wake)
	})
}
