//go:build testhooks

package apitest

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type FullIssueRead struct {
	Key     string
	OpenAsk string
}

func CreateIssueAsk(t *testing.T, handler http.Handler, key, question string) string {
	t.Helper()
	response := SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/asks", map[string]any{
		"question": question,
		"options":  []map[string]string{{"label": "Yes"}, {"label": "No"}},
		"actor":    SessionActor(),
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue ask %q: status=%d body=%s", question, response.Code, response.Body.String())
	}
	return DecodeBody[model.Ask](t, response).ID
}

type CountedRead struct{}

func CountedGet(t *testing.T, handler http.Handler, target string) *httptest.ResponseRecorder {
	t.Helper()
	ctx := context.WithValue(context.Background(), CountedRead{}, true)
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

type RoundTrips struct {
	Mu            sync.Mutex
	statements    []string
	batched       []string
	localSettings int
	setTags       int
}

func (r *RoundTrips) Take() []string {
	trips, _ := r.TakeBatched()
	return trips
}

func (r *RoundTrips) TakeBatched() (trips, batched []string) {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	trips, batched = r.statements, r.batched
	r.statements, r.batched = nil, nil
	return trips, batched
}

func (r *RoundTrips) Record(ctx context.Context, statement string) {
	if ctx.Value(CountedRead{}) == nil {
		return
	}
	r.Mu.Lock()
	defer r.Mu.Unlock()
	r.statements = append(r.statements, statement)
}

func (r *RoundTrips) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.Record(ctx, data.SQL)
	return ctx
}

func (r *RoundTrips) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *RoundTrips) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	r.Record(ctx, "batch of "+strconv.Itoa(data.Batch.Len())+" statements")
	return ctx
}

func (r *RoundTrips) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	if ctx.Value(CountedRead{}) == nil {
		return
	}
	r.Mu.Lock()
	defer r.Mu.Unlock()
	r.batched = append(r.batched, data.SQL)
	switch {
	case data.Err != nil:
	case data.SQL == store.LocalSettingSQL:
		r.localSettings++
	case data.CommandTag.String() == "SET":
		r.setTags++
	}
}

func (r *RoundTrips) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func IsViewerResolve(statement string) bool {
	return statement == access.VisibleProjectsSQL
}

func WithoutViewerResolve(t *testing.T, statements []string) []string {
	t.Helper()
	resolves := 0
	for _, statement := range statements {
		if IsViewerResolve(statement) {
			resolves++
		}
	}
	if resolves != 1 {
		t.Fatalf("the request resolved its caller's viewer %d times, want the sight gate's once:\n%s",
			resolves, strings.Join(RoundTripLines(statements), "\n"))
	}
	return slices.DeleteFunc(slices.Clone(statements), IsViewerResolve)
}
