//go:build testhooks

package checkstest

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const SiblingChecks = ":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\n" +
	"The server records a result against a check.\n" +
	":::\n\n" +
	":::check{#k3 surface=\"cli\" run=\"go test ./...\"}\n" +
	"A sibling check nobody reworded.\n" +
	":::\n"

const SiblingChecksReworded = ":::check{#k1 surface=\"cli\" run=\"go test ./...\"}\n" +
	"The server records a result against a check, named by its block id.\n" +
	":::\n\n" +
	":::check{#k3 surface=\"cli\" run=\"go test ./...\"}\n" +
	"A sibling check nobody reworded.\n" +
	":::\n"

func ResultEventsOn(t *testing.T, database *store.Store, key string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from events where issue_key = $1 and type = 'result.recorded'
	`, key).Scan(&count); err != nil {
		t.Fatalf("count %s's result.recorded events: %v", key, err)
	}
	return count
}

func ReadResultsAt(t *testing.T, handler http.Handler, issue, at string) apitest.IssueResults {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet,
		"/api/v1/issues/"+issue+"/results?at="+at, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the results of %s at %s: status=%d body=%s", issue, at, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[apitest.IssueResults](t, response)
}

func ServedCheckMembers(t *testing.T, handler http.Handler, issue string) map[string]map[string]json.RawMessage {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/results", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the results of %s: status=%d body=%s", issue, response.Code, response.Body.String())
	}
	read := apitest.DecodeBody[struct {
		Checks []map[string]json.RawMessage `json:"checks"`
	}](t, response)
	checks := map[string]map[string]json.RawMessage{}
	for _, check := range read.Checks {
		var id string
		if err := json.Unmarshal(check["block_id"], &id); err != nil {
			t.Fatalf("read a check's block id from %s: %v", response.Body.String(), err)
		}
		checks[id] = check
	}
	return checks
}

func RequireCheckMember(t *testing.T, checks map[string]map[string]json.RawMessage, blockID, name, want string) {
	t.Helper()
	check, ok := checks[blockID]
	if !ok {
		t.Fatalf("the results read serves no check %s", blockID)
	}
	held, present := check[name]
	switch {
	case want == "" && present:
		t.Errorf("check %s serves %s = %s, want the key left out", blockID, name, held)
	case want != "" && string(held) != want:
		t.Errorf("check %s serves %s = %s (present %t), want %s", blockID, name, held, present, want)
	}
}
