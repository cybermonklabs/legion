package main

import (
	"bytes"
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
// write of the request's: when the close's own transaction meets a serialization failure, the
// close runs again as a second attempt, the issue is closed once, and a repeat under the key
// answers as the first request did. It is never answered 409 KEY_COMMITTED for a close that did
// not commit, which would leave the issue open under a key that says it closed.
//
// The conflict is armed on writing transaction 1 of one close and on writing transaction 2 of
// another, so one of them meets the first write of the close's own transaction whether or not
// the settlement before it counts as a transaction of the attempt.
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
			ranAgain := false
			for _, transaction := range []int{1, 2} {
				key, artifact := process.createIssueIn(t, project, fmt.Sprintf("Close after its settlement: %s, %d", route.name, transaction), "A spec the close settles.")
				waitForSettlementOwed(t, database, artifact, true)
				path, body := route.path(key), route.body(t, key)
				headers := asKeyed(dispatchTestLogin, fmt.Sprintf("close-after-its-settlement-%s-%d", route.name, transaction))
				fault := armBinaryConflict(t, process, route.method, path, "40001", 1, transaction, "before_first_write")
				first := process.send(t, route.method, path, body, headers)
				clearBinaryConflict(t, process, fault)
				attempts := readBinaryWriteAttempts(t, process, route.method, path)
				if first.status != http.StatusOK {
					t.Fatalf("conflict on writing transaction %d: the close answered %s, want HTTP 200; attempts %+v", transaction, first, attempts)
				}
				repeat := process.send(t, route.method, path, body, headers)
				if repeat.status != first.status || !bytes.Equal(repeat.body, first.body) {
					t.Fatalf("conflict on writing transaction %d: the repeat under the key answered %s, want the first answer %s", transaction, repeat, first)
				}
				requireAttemptIssueStatus(t, database, key, "done")
				requireAttemptEvents(t, database, key, "issue.closed", 1)
				if len(attempts) == 2 && attempts[0].SQLState == "40001" && attempts[1].Status == http.StatusOK {
					ranAgain = true
				}
			}
			if !ranAgain {
				t.Fatal("no close met the conflict at its own write and ran again as a second attempt")
			}
		})
	}
}
