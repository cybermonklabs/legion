//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func BoundAtCut(t testing.TB, statement string, cut asof.Cut) string {
	t.Helper()
	bound, err := asof.Bind(statement, cut)
	if err != nil {
		t.Fatalf("bind a statement to the cut %s: %v", cut, err)
	}
	return bound
}

func CreateAtCutIssue(t *testing.T, handler http.Handler, project, title string, fields map[string]any) string {
	t.Helper()
	body := map[string]any{"project": project, "title": title}
	maps.Copy(body, fields)
	return AsOfIssue(t, handler, body).Key
}

func CutAfterSettling(t *testing.T, database *store.Store, settle func()) asof.Cut {
	t.Helper()
	settle()
	cut := DatabaseCut(t, database)
	AwaitDatabasePast(t, database, cut.Time())
	return cut
}

func SharedBlocks(t testing.TB, database *store.Store, statement string, arguments ...any) (float64, json.RawMessage) {
	t.Helper()
	explaintest.AnalyzedPlanUnder(t, context.Background(), database.Pool, statement, nil, arguments...)
	plan := explaintest.AnalyzedPlanUnder(t, context.Background(), database.Pool, statement, nil, arguments...)
	top := explaintest.Nodes(t, plan)[0]
	return top.SharedHitBlocks + top.SharedReadBlocks, plan
}
