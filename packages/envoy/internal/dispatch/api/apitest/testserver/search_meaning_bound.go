//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func EndSearchStatementsAt(t *testing.T, served *api.ServerForTest, at time.Duration) {
	t.Helper()
	bound := (*api.ServerSearchBoundForTest(served))
	(*api.ServerSearchBoundForTest(served)) = at
	testcleanup.Add(t, func() { (*api.ServerSearchBoundForTest(served)) = bound })
}

type meaningWorld struct {
	Handler  http.Handler
	Database *store.Store
	Served   *api.ServerForTest
	Trace    *apitest.StatementTrace
	Issue    string
}

func NewMeaningWorld(t *testing.T, serverClock clock.Clock) *meaningWorld {
	t.Helper()
	const title, spec = "Celestial navigation device maintenance", "Routine upkeep notes."
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{
		apitest.IssueEmbeddingText(title, spec): apitest.AngledVector(0.9, 2),
		apitest.MeaningQuery:                    apitest.QueryVector(),
	}}
	trace := &apitest.StatementTrace{}
	handler, database, _, served := NewRegisteredTestServer(t, TestServerOptions{Embedder: embedder, Tracer: trace, Clock: serverClock})
	issue := apitest.CreateInteractionIssue(t, handler, "MEANING", title, spec)
	apitest.ProcessAllPending(t, database, embedder)
	return &meaningWorld{Handler: handler, Database: database, Served: served, Trace: trace, Issue: issue.Key}
}

func (w *meaningWorld) Search(ctx context.Context) <-chan *httptest.ResponseRecorder {
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		recorder := httptest.NewRecorder()
		w.Handler.ServeHTTP(recorder, apitest.AliceSearch(ctx, "/api/v1/search", "q="+apitest.MeaningQuery))
		answered <- recorder
	}()
	return answered
}
