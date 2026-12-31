//go:build testhooks

package testserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/hubtest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func PresentSearchArguments(t testing.TB, ctx context.Context, database *store.Store, parameters core.SearchParametersForTest, arguments []any) []any {
	t.Helper()
	apitest.DrainSearchItems(t, ctx, database)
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
	arms := core.MeaningQueueArmsForTest(parameters, (*api.ServerDepsForTest(served)).MeaningVectorArms && filled)
	if len(arms) == 0 {
		return arguments
	}
	queue := core.ServerNewMeaningQueueForTest(served.Server, parameters, arms, core.MeaningVectorReadProjectsForTest(parameters),
		core.SearchParametersBoundClockForTest(parameters).Now().Add(core.SearchStatementBoundForAPI), identity, nil)
	if err := core.MeaningQueueJoinForTest(queue, ctx, tx, vector); err != nil {
		t.Fatalf("run the meaning queue of %q: %v", (*core.SearchParametersTextForTest(&parameters)), err)
	}
	return core.SearchMeaningUnreadBoundForTest(statement, core.MeaningPageBindingsForTest(arguments, queue))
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
	path, err := core.SearchBM25PathForForTest(ctx, tx, parameters, engine, matched)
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
	var raw []byte
	if err := tx.QueryRow(ctx, explain+read, core.SearchBM25ReadArgumentsForTest(parameters, engine, names)...).Scan(&raw); err != nil {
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
		search.RunSearchItemsWorker(ctx, database, wake)
	})
}
