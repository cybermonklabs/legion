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

// ReadChecksAtTheCut reads the checks that results lists at cut, as checks or as the items of a list, and gives them by block
// with the members that the read names as left out.
func ReadChecksAtTheCut(t *testing.T, handler http.Handler, results string, cut asof.Cut) (map[string]apitest.CheckReadAtTheCut, string) {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, WithAsOf(t, results, cut), nil, "alice")
	if response.Code != http.StatusOK || response.Header().Get(contracts.DispatchAsOfHeader) != cut.String() {
		t.Fatalf("the read at the cut %s: status=%d %s=%q body=%s", cut, response.Code, contracts.DispatchAsOfHeader,
			response.Header().Get(contracts.DispatchAsOfHeader), response.Body.String())
	}
	var answer struct {
		Checks []map[string]any `json:"checks"`
		Items  []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the read at the cut %s: %v", cut, err)
	}
	list, listed := "/checks/", answer.Checks
	if answer.Items != nil {
		list, listed = "/items/", answer.Items
	}
	checks := map[string]apitest.CheckReadAtTheCut{}
	for index, members := range listed {
		check := apitest.CheckReadAtTheCut{Place: list + strconv.Itoa(index), Members: members}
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
