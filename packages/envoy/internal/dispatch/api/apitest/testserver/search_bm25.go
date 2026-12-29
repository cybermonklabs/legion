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
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func PresentSearchArguments(t testing.TB, ctx context.Context, database *store.Store, parameters api.SearchParametersForTest, arguments []any) []any {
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
	return PresentSearchArguments(t, ctx, database, parameters, api.SearchQueryArgumentsForTest(ctx, parameters))
}

func PresentMeaningArguments(t testing.TB, ctx context.Context, database *store.Store, parameters api.SearchParametersForTest, vector []float32, identity string) []any {
	t.Helper()
	return PresentSearchArguments(t, ctx, database, parameters,
		api.SearchMeaningQueryArgumentsForTest(ctx, parameters, vector, identity))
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

func Bm25ReadOf(t testing.TB, database *store.Store, parameters api.SearchParametersForTest) (string, api.SearchBM25PathForTest) {
	t.Helper()
	path := SearchPathOf(t, database, parameters)
	return Bm25ReadOn(parameters, path), path
}

func Bm25ReadOn(parameters api.SearchParametersForTest, path api.SearchBM25PathForTest) string {
	read, _ := api.SearchParametersBm25ReadForTest(parameters, path)
	return read
}

func SearchPathOf(t testing.TB, database *store.Store, parameters api.SearchParametersForTest) api.SearchBM25PathForTest {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	engine, err := api.ReadSearchEngineForTest(ctx, tx, (*api.SearchParametersTextForTest(&parameters)))
	if err != nil {
		t.Fatalf("read %q: %v", (*api.SearchParametersTextForTest(&parameters)), err)
	}
	path, err := api.SearchBM25PathForForTest(ctx, tx, parameters, engine)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func bm25ReadPlan(t testing.TB, ctx context.Context, database *store.Store, parameters api.SearchParametersForTest, settings ...string) (json.RawMessage, api.SearchBM25PathForTest) {
	t.Helper()
	read, path := Bm25ReadOf(t, database, parameters)
	return ExplainBM25Read(t, ctx, database, "explain (format json) ", read, path, parameters, settings...), path
}

func ExplainBM25Read(t testing.TB, ctx context.Context, database *store.Store, explain, read string, path api.SearchBM25PathForTest,
	parameters api.SearchParametersForTest, settings ...string) json.RawMessage {
	t.Helper()
	apitest.DrainSearchItems(t, ctx, database)
	return ExplainBM25ReadOnCurrentItems(t, ctx, database, explain, read, path, parameters, settings...)
}

func ExplainBM25ReadOnCurrentItems(t testing.TB, ctx context.Context, database *store.Store, explain, read string, path api.SearchBM25PathForTest,
	parameters api.SearchParametersForTest, settings ...string) json.RawMessage {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the bm25 read's plan transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	engine, err := api.ReadSearchEngineForTest(ctx, tx, (*api.SearchParametersTextForTest(&parameters)))
	if err != nil {
		t.Fatalf("read %q: %v", (*api.SearchParametersTextForTest(&parameters)), err)
	}
	for _, setting := range append([]string{api.SearchBM25ReadPlanSettingsForTest}, settings...) {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	_, names := api.SearchParametersBm25ReadForTest(parameters, path)
	var raw []byte
	if err := tx.QueryRow(ctx, explain+read, api.SearchBM25ReadArgumentsForTest(parameters, engine, names)...).Scan(&raw); err != nil {
		t.Fatalf("explain the bm25 read for %q: %v", (*api.SearchParametersTextForTest(&parameters)), err)
	}
	if _, err := tx.Exec(ctx, api.SearchBM25ReadPlanResetForTest); err != nil {
		t.Fatalf("%s: %v", api.SearchBM25ReadPlanResetForTest, err)
	}
	return explaintest.OnePlan(t, raw)
}

func ReadBM25ForTest(ctx context.Context, tx pgx.Tx, parameters api.SearchParametersForTest, bound time.Duration) (api.SearchBM25ReadForTest, error) {
	for _, setting := range api.SearchParametersReadScanForTest(parameters, nil) {
		if _, err := tx.Exec(ctx, setting); err != nil {
			return api.SearchBM25ReadForTest{}, err
		}
	}
	return api.ReadBM25ForTest(ctx, tx, parameters, bound)
}

func RequireBM25ReadThroughItsIndexes(t testing.TB, name string, tree apitest.SearchPlanTree, kinds api.SearchKindsForTest, path api.SearchBM25PathForTest) {
	t.Helper()
	conditionFirst := map[string]int{}
	var want []string
	named := false
	for index, kind := range api.SearchIndexedKindsForTest {
		if kinds&(1<<index) != 0 {
			continue
		}
		if path == api.SearchBM25NarrowForTest {
			conditionFirst[kind] = 0
		}
		body := api.SearchBM25KindIndexForTest(kind)
		if path == api.SearchBM25WideForTest {
			body = api.SearchBM25IndexForTest
		}
		want = append(want, body)
		if api.SearchBM25NamedForTest(kind) {
			named = true
			want = append(want, api.SearchBM25KindNameIndexForTest(kind))
		}
	}
	slices.Sort(want)
	var got []string
	everyWord, byCtid, texts := 0, 0, 0
	for _, read := range apitest.SearchItemsReads(tree) {
		kind, inCondition := strings.CutPrefix(read.Cte, "CTE condition_")
		_, asked := conditionFirst[kind]
		switch {
		case apitest.IsStatusCommentItemRead(read):
		case inCondition && asked && read.Type == "Tid Scan":
			conditionFirst[kind]++
		case read.Type == "Index Scan" && strings.Contains(read.OrderBy, "<@>"):
			got = append(got, read.Index)
		case named && read.Type == "Index Scan" && read.Index == api.SearchBM25NameIndexForTest && strings.Contains(read.IndexCond, "@@"):
			everyWord++
		case read.Type == "Tid Scan" && read.Alias == "candidate_text":
			texts++
		case named && read.Type == "Tid Scan":
			byCtid++
		default:
			t.Errorf("%s's bm25 read reads search_items by a %s of %q under %q ordered by %q in %q, want an Index Scan ordered by its BM25 score, "+
				"for the title list a Boolean scan of %s or a read by ctid, a read of a candidate's text by ctid, or on the narrow path a "+
				"kind's condition-first rows by ctid:\n%s",
				name, read.Type, read.Index, read.IndexCond, read.OrderBy, read.Cte, api.SearchBM25NameIndexForTest, explaintest.Outline(t, tree.Plan))
		}
	}
	for kind, reads := range conditionFirst {
		if reads > 1 {
			t.Errorf("%s's bm25 read reads the condition-first rows of %s %d times, want at most once:\n%s", name, kind, reads, explaintest.Outline(t, tree.Plan))
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("%s's bm25 read on path %s reads search_items through %q, want %q, one ordered scan for each list:\n%s",
			name, path, got, want, explaintest.Outline(t, tree.Plan))
	}
	if named && (everyWord == 0 || byCtid != 1) {
		t.Errorf("%s's bm25 read holds %d Boolean scans of %s and %d reads by ctid, want the title list's few names read through "+
			"at least one such scan and read once by ctid:\n%s", name, everyWord, api.SearchBM25NameIndexForTest, byCtid, explaintest.Outline(t, tree.Plan))
	}
	if texts != 1 {
		t.Errorf("%s's bm25 read holds %d reads of a candidate's text by ctid, want one, which its score is computed from:\n%s",
			name, texts, explaintest.Outline(t, tree.Plan))
	}
}

func countPlan(t testing.TB, ctx context.Context, database *store.Store, parameters api.SearchParametersForTest, settings ...string) json.RawMessage {
	t.Helper()
	count := api.SearchParametersBm25CountForTest(parameters)
	if count == "" {
		t.Fatalf("a search of %+v has no count statement to explain", parameters)
	}
	apitest.DrainSearchItems(t, ctx, database)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the count's plan transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	engine, err := api.ReadSearchEngineForTest(ctx, tx, (*api.SearchParametersTextForTest(&parameters)))
	if err != nil {
		t.Fatalf("read %q: %v", (*api.SearchParametersTextForTest(&parameters)), err)
	}
	settings = append(slices.Clone(settings), api.SearchParametersCountScanForTest(parameters)...)
	for _, setting := range settings {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain (format json) "+count, api.SearchBM25CountArgumentsForTest(parameters, engine)...).Scan(&raw); err != nil {
		t.Fatalf("explain the capped count for %q: %v", (*api.SearchParametersTextForTest(&parameters)), err)
	}
	return explaintest.OnePlan(t, raw)
}

func RequirePresentSearchReads(t testing.TB, ctx context.Context, database *store.Store, name string, parameters api.SearchParametersForTest,
	plan json.RawMessage, settings ...string) {
	t.Helper()
	read, path := bm25ReadPlan(t, ctx, database, parameters, settings...)
	RequireBM25ReadThroughItsIndexes(t, name, apitest.NewSearchPlanTree(t, read), api.SearchKindsCandidateKindsForTest((*api.SearchParametersKindsForTest(&parameters))), path)
	apitest.RequireCountReadsTheGINIndex(t, name, apitest.NewSearchPlanTree(t, countPlan(t, ctx, database, parameters, settings...)))
	if apitest.RequireSearchItemsReadByKeyOrWord(t, name, apitest.NewSearchPlanTree(t, plan)) == 0 {
		t.Errorf("%s reads search_items nowhere, so its totals test no fused hit:\n%s", name, explaintest.Outline(t, plan))
	}
}
