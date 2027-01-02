//go:build testhooks

package testserver

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func ReadChecksAtTheCut(t *testing.T, handler http.Handler, results string, cut asof.Cut) (map[string]apitest.CheckReadAtTheCut, string) {
	t.Helper()
	return ReadChecksAtTheCutAs(t, handler, results, cut, "alice")
}

func ReadChecksAtTheCutAs(t *testing.T, handler http.Handler, results string, cut asof.Cut, login string) (map[string]apitest.CheckReadAtTheCut, string) {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, WithAsOf(t, results, cut), nil, login)
	if response.Code != http.StatusOK || response.Header().Get(contracts.DispatchAsOfHeader) != cut.String() {
		t.Fatalf("the read at the cut %s: status=%d %s=%q body=%s", cut, response.Code, contracts.DispatchAsOfHeader,
			response.Header().Get(contracts.DispatchAsOfHeader), response.Body.String())
	}
	var answer struct {
		Checks []map[string]any `json:"checks"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the read at the cut %s: %v", cut, err)
	}
	checks := map[string]apitest.CheckReadAtTheCut{}
	for index, members := range answer.Checks {
		check := apitest.CheckReadAtTheCut{Place: "/checks/" + strconv.Itoa(index), Members: members}
		held, _ := members["results"].([]any)
		for _, element := range held {
			result, _ := element.(map[string]any)
			check.Results = append(check.Results, result)
		}
		id, _ := members["block_id"].(string)
		checks[id] = check
	}
	return checks, response.Header().Get(contracts.DispatchAsOfAbsentHeader)
}

func SettlePendingDocuments(t *testing.T, database *store.Store, served *api.ServerForTest) {
	t.Helper()
	documents := RoutedDocuments(t, served)
	owed := apitest.PendingSettlementIDs(t, database)
	for _, id := range owed {
		documents.SettleNow(id)
	}
	if len(owed) == 0 {
		return
	}
	testwait.Until(t, "pending document settlements to commit (artifact ids still owed)", func() ([]string, bool) {
		remaining := apitest.PendingSettlementIDs(t, database)
		return remaining, len(remaining) == 0
	})
}

func SettledResultsCut(t *testing.T, database *store.Store, served *api.ServerForTest) asof.Cut {
	t.Helper()
	SettlePendingDocuments(t, database, served)
	SettleServed(t, served)
	cut := apitest.DatabaseCut(t, database)
	apitest.AwaitDatabasePast(t, database, cut.Time())
	return cut
}
