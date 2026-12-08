package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAKeyedCloseIsNotMarkedCommittedByItsSettlement holds a keyed close of an issue whose spec
// still owes its settlement to the request key's contract. The close settles the spec in a
// transaction of its own before it writes (settleIssueBeforeClose), and that transaction is no
// write of the request's: when the close's own transaction then meets a serialization failure, a
// repeat under the same key closes the issue once. It is never answered 409 KEY_COMMITTED for a
// close that did not commit, which would leave the issue open under a key that says it closed.
func TestAKeyedCloseIsNotMarkedCommittedByItsSettlement(t *testing.T) {
	database := storetest.Open(t)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		// The spec owes its settlement until the close settles it.
		SettleDelay: time.Hour,
		Env:         map[string]string{"DISPATCH_TEST_HOOKS": "1"},
	})
	process.waitHealthy(t)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("%s\n%s", dispatchOutputHeading, process.Output.String())
		}
	})
	const project = "SETTLE"
	process.createProject(t, project, "A close that settles first")
	lastSeq := func(t *testing.T, key string) int {
		t.Helper()
		var issue struct {
			LastSeq int `json:"last_seq"`
		}
		if err := json.Unmarshal(process.call(t, http.MethodGet, "/api/v1/issues/"+key, "", http.StatusOK), &issue); err != nil {
			t.Fatalf("read %s's last_seq: %v", key, err)
		}
		return issue.LastSeq
	}
	for _, route := range []struct {
		name   string
		method string
		path   func(key string) string
		body   func(t *testing.T, key string) string
	}{
		{
			name: "plain_patch", method: http.MethodPatch,
			path: func(key string) string { return "/api/v2/issues/" + key },
			body: func(*testing.T, string) string { return `{"status":"done"}` },
		},
		{
			name: "marked_status_write", method: http.MethodPost,
			path: func(key string) string { return "/api/v2/issues/" + key + "/status-writes" },
			body: func(t *testing.T, key string) string {
				return fmt.Sprintf(`{"status":"done","expected_sequence":%d,"write_id":%q}`, lastSeq(t, key), uuid.NewString())
			},
		},
	} {
		t.Run(route.name, func(t *testing.T) {
			key, artifact := process.createIssueIn(t, project, "Close after its settlement: "+route.name, "A spec the close settles.")
			waitForSettlementOwed(t, database, artifact, true)
			path, body := route.path(key), route.body(t, key)
			headers := asKeyed(dispatchTestLogin, "close-after-its-settlement-"+route.name)
			// Writing transaction 1 is the settlement the close runs first; 2 is the close's own.
			fault := armBinaryConflict(t, process, route.method, path, "40001", 1, 2, "before_first_write")
			process.send(t, route.method, path, body, headers)
			clearBinaryConflict(t, process, fault)
			waitForSettlementOwed(t, database, artifact, false)

			repeat := process.send(t, route.method, path, body, headers)
			requireBinaryAnswer(t, repeat, http.StatusOK)
			requireAttemptIssueStatus(t, database, key, "done")
			requireAttemptEvents(t, database, key, "issue.closed", 1)
		})
	}
}
