//go:build testhooks

package testserver

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

type AsOfThreadWorld struct {
	Handler http.Handler
	Served  *api.ServerForTest
	Issue   string
}

func NewAsOfThreadWorld(t *testing.T, project string) (*AsOfThreadWorld, func() asof.Cut) {
	t.Helper()
	return NewAsOfThreadWorldOn(t, project, apitest.NewAsOfListener(t))
}

func NewAsOfThreadWorldOn(t *testing.T, project, envoyURL string) (*AsOfThreadWorld, func() asof.Cut) {
	t.Helper()
	handler, database, _, served := NewRegisteredTestServer(t, TestServerOptions{EnvoyURL: envoyURL, Clock: clock.Real(), Relay: true})
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "Threads at a cut"}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodPut, "/api/v1/projects/"+project+"/default-assignee", map[string]any{"assignee": "alice"}, "alice")
	world := &AsOfThreadWorld{Handler: handler, Served: served}
	world.Issue = apitest.AsOfIssue(t, handler, map[string]any{"project": project, "title": "Threads read at a cut"}).Key
	cut := func() asof.Cut {
		t.Helper()
		world.Settle(t)
		return apitest.DatabaseCut(t, database)
	}
	return world, cut
}

func (w *AsOfThreadWorld) Settle(t *testing.T) {
	t.Helper()
	apitest.AwaitEveryIntentSettled(t, api.ServerDepsForTest(w.Served).Store)
	AwaitBackgroundWrites(t, w.Served)
	SafeHorizon(t, w.Served)
}

func (w *AsOfThreadWorld) Comment(t *testing.T, body map[string]any) string {
	t.Helper()
	return apitest.DecodeBody[model.Comment](t, apitest.AsOfWrite(t, w.Handler, http.MethodPost, "/api/v1/issues/"+w.Issue+"/comments", body, "alice")).ID
}

func (w *AsOfThreadWorld) Message(t *testing.T, body map[string]any, login string) model.Message {
	t.Helper()
	return apitest.DecodeBody[model.Message](t, apitest.AsOfWrite(t, w.Handler, http.MethodPost, "/api/v1/issues/"+w.Issue+"/messages", body, login))
}

func (w *AsOfThreadWorld) ReadAt(t *testing.T, target string, cut asof.Cut) (any, []string) {
	t.Helper()
	response := apitest.DispatchRequest(t, w.Handler, http.MethodGet, WithAsOf(t, target, cut), nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as of the cut: status=%d body=%s", target, response.Code, response.Body.String())
	}
	if named := response.Header().Get(contracts.DispatchAsOfHeader); named != cut.String() {
		t.Fatalf("GET %s as of the cut: %s is %q, want the cut %s: the route answers the present", target, contracts.DispatchAsOfHeader, named, cut)
	}
	return apitest.DecodeAsOfAnswer(t, target, response), apitest.AbsentPointers(response.Header().Get(contracts.DispatchAsOfAbsentHeader))
}

func (w *AsOfThreadWorld) ReadNow(t *testing.T, target string) any {
	t.Helper()
	response := apitest.DispatchRequest(t, w.Handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s at the present: status=%d body=%s", target, response.Code, response.Body.String())
	}
	return apitest.DecodeAsOfAnswer(t, target, response)
}

type EventReads struct{ apitest.ListReadStatements }

func (r *EventReads) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, queued := range data.Batch.QueuedQueries {
		r.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: queued.SQL, Args: queued.Arguments})
	}
	return ctx
}

func (r *EventReads) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (r *EventReads) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (r *EventReads) ReadAtTheCut(t *testing.T, handler http.Handler, database *store.Store, target string, cut asof.Cut, tables ...string) apitest.RowsRead {
	t.Helper()
	r.Take()
	began := time.Now()
	response := apitest.CountedGet(t, handler, WithAsOf(t, target, cut))
	t.Logf("RRC ReadAtTheCut GET %s took %s", target, time.Since(began).Round(time.Millisecond))
	defer func(began time.Time) {
		t.Logf("RRC ReadAtTheCut explains of %s took %s", target, time.Since(began).Round(time.Millisecond))
	}(time.Now())
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as of the cut: status=%d body=%s", target, response.Code, apitest.AbbreviateAnswer(response.Body.Bytes()))
	}
	took := apitest.RowsRead{Answer: response.Body.String()}
	for _, statement := range r.Take() {
		head := strings.ToLower(strings.TrimSpace(statement.Sql))
		if !strings.HasPrefix(head, "select") && !strings.HasPrefix(head, "with") {
			continue
		}
		var explained []byte
		if err := database.Pool.QueryRow(t.Context(), "explain (analyze, buffers, format json) "+statement.Sql, statement.Args...).Scan(&explained); err != nil {
			t.Fatalf("explain %s: %v", statement.Sql, err)
		}
		plan := explaintest.OnePlan(t, explained)
		relations := map[string]float64{}
		for _, scan := range explaintest.ScanReads(t, plan) {
			relations[scan.Relation] += scan.RowsRead
		}
		t.Logf("RRC ReadAtTheCut %s plan relations %v", target, relations)
		var whole struct {
			TempWrittenBlocks float64 `json:"Temp Written Blocks"`
		}
		if err := json.Unmarshal(plan, &whole); err != nil {
			t.Fatalf("read the plan of %s: %v", statement.Sql, err)
		}
		took.Temporary += whole.TempWrittenBlocks
		for _, scan := range explaintest.ScanReads(t, plan) {
			if (len(tables) == 0 || slices.Contains(tables, scan.Relation)) && scan.RowsRead > 0 {
				took.Rows += scan.RowsRead
				took.Scans = append(took.Scans, scan.String())
			}
		}
	}
	if took.Rows == 0 {
		t.Fatalf("GET %s as of the cut read no row of the tables %v, so nothing of it was counted", target, tables)
	}
	return took
}
