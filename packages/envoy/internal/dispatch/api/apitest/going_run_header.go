//go:build testhooks

package apitest

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func RequestForRun(t *testing.T, handler http.Handler, method, target string, body any, login, run string) *httptest.ResponseRecorder {
	t.Helper()
	var data []byte
	if body != nil {
		var err error
		if data, err = json.Marshal(body); err != nil {
			t.Fatalf("encode request body: %v", err)
		}
	}
	request := httptest.NewRequest(method, target, bytes.NewReader(data))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", login)
	request.Header.Set(contracts.GoingRunHeader, run)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func RunWindowAhead(t *testing.T, database *store.Store, run string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(),
		`update going_requests set ends_at = now() + interval '1 hour' where id = $1::uuid`, run); err != nil {
		t.Fatalf("move run %s's window ahead: %v", run, err)
	}
}

func ChangedByRunCount(t *testing.T, database *store.Store, kind, id, run string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from graph_tuples
		where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = $4 and to_id = $5
	`, kind, id, graphstore.TupleChangedByRun, graphstore.KindInteraction, run).Scan(&count); err != nil {
		t.Fatalf("count the changed_by_run of %s/%s to run %s: %v", kind, id, run, err)
	}
	return count
}

func TuplesIntoRun(t *testing.T, database *store.Store, run string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from graph_tuples where to_kind = $1 and to_id = $2
	`, graphstore.KindInteraction, run).Scan(&count); err != nil {
		t.Fatalf("count the tuples into run %s: %v", run, err)
	}
	return count
}
