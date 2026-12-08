package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAKeyedCloseThatSettlesFirstRunsAgainAfterItsOwnConflict holds a keyed close of an issue whose
// spec still owes its settlement to the write attempts' contract. The close settles the spec in a
// transaction of its own before it writes (settleIssueBeforeClose), and that transaction is no
// write of the request's: its commit marks no Idempotency-Key and makes nothing durable. So when the
// close's own transaction meets a serialization failure at its first write, the request runs a
// second attempt, which settles nothing new and closes the issue once, the key is marked by the
// close's own commit, and a repeat under the key is answered the first answer. A document room the
// settlement fails is still the request's to wait for: the second attempt starts only once that
// room has recovered. Each case runs through the plain PATCH and through the marked status write.
//
// The conflict is armed at the attempt's first writing transaction, which is the close's own only
// because the settlement's transaction is no writing transaction of the attempt: where the
// settlement carries the request's attempt, the conflict meets the settlement, which runs again
// and commits, the close commits in that same attempt, and no second attempt runs.
func TestAKeyedCloseThatSettlesFirstRunsAgainAfterItsOwnConflict(t *testing.T) {
	t.Parallel()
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
	const project = "RERUN"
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
	routes := []struct {
		name   string
		method string
		path   func(key string) string
		body   func(t *testing.T, key string) string
	}{
		{
			name: "patch", method: http.MethodPatch,
			path: func(key string) string { return "/api/v2/issues/" + key },
			body: func(*testing.T, string) string { return `{"status":"done"}` },
		},
		{
			name: "status_write", method: http.MethodPost,
			path: func(key string) string { return "/api/v2/issues/" + key + "/status-writes" },
			body: func(t *testing.T, key string) string {
				return fmt.Sprintf(`{"status":"done","expected_sequence":%d,"write_id":%q}`, lastSeq(t, key), uuid.NewString())
			},
		},
	}
	// How long the failed room's eviction is held, so its recovery comes at least that long after
	// its failure, and a second attempt that did not wait for it would start before it.
	const roomRecoveryHold = 2 * time.Second
	const spec = "A spec the close settles."
	for _, failsRoom := range []bool{false, true} {
		for _, route := range routes {
			name := "plain_" + route.name
			if failsRoom {
				name = "failed_room_" + route.name
			}
			t.Run(name, func(t *testing.T) {
				key, artifact := process.createIssueIn(t, project, "Close after its settlement: "+name, spec)
				waitForSettlementOwed(t, database, artifact, true)
				if failsRoom {
					// A browser's edit drops the paragraph's block id, so the settlement stamps one into
					// the room and stores the stamp, and the stamp's commit fails: the settlement
					// fails the room. The text stays as it was, so the settlement writes no version
					// and appends no event, and the marked write's expected_sequence still holds.
					// The editor stays connected until then, as a departure would settle the spec.
					editor := process.openEditor(t, artifact, spec+"\n")
					before := storedDocumentHead(t, database, artifact)
					dropTheBlockID(t, editor)
					testwait.Until(t, "the editor's update to be stored", func() (int64, bool) {
						head := storedDocumentHead(t, database, artifact)
						return head, head > before
					})
					failFirstSettlementCommit(t, database, artifact, "fail_settlement_commit_"+route.name)
					holdFailedRoomRecovery(t, process, artifact, roomRecoveryHold)
					defer holdFailedRoomRecovery(t, process, artifact, 0)
				}
				path, body := route.path(key), route.body(t, key)
				idempotencyKey := "close-after-its-settlement-" + name
				headers := asKeyed(dispatchTestLogin, idempotencyKey)
				fault := armBinaryConflict(t, process, route.method, path, "40001", 1, 1, "before_first_write")
				first := process.send(t, route.method, path, body, headers)
				clearBinaryConflict(t, process, fault)
				requireBinaryAnswer(t, first, http.StatusOK)

				// The fault fired in the first attempt, which the request ran again.
				attempts := requireRetriedBinaryWrite(t, process, route.method, path, "40001", "", fault, http.StatusOK)
				if attempts[0].WritingTransactions != 1 || len(attempts[0].DurableReasons) != 0 {
					t.Fatalf("the first attempt counted %d writing transactions and was made durable by %q; want the close's own "+
						"transaction alone, refused, and nothing durable: the settlement's commit is no write of the attempt",
						attempts[0].WritingTransactions, attempts[0].DurableReasons)
				}
				rooms := attempts[0].Rooms
				switch {
				case !failsRoom && len(rooms) != 0:
					t.Fatalf("the first attempt waited for rooms %+v; want none, as no room failed", rooms)
				case failsRoom && len(rooms) == 0:
					t.Fatalf("the first attempt waited for no room; want the room of %s, which its settlement failed", artifact)
				}
				for _, room := range rooms {
					if room.ArtifactID != artifact || room.Generation == 0 || room.FailedAt.IsZero() ||
						room.RecoveredAt.Sub(room.FailedAt) < roomRecoveryHold || attempts[1].StartedAt.Before(room.RecoveredAt) {
						t.Fatalf("attempt 2 started at %s; want it to start after the room of %s, which the settlement failed, "+
							"was held for %s and recovered: %+v", attempts[1].StartedAt, artifact, roomRecoveryHold, rooms)
					}
				}

				// The settlement committed, the issue closed once, and the close's own commit marked the key.
				if settlementOwed(t, database, artifact) {
					t.Fatalf("%s still owes its settlement after the close answered", artifact)
				}
				requireAttemptIssueStatus(t, database, key, "done")
				requireAttemptEvents(t, database, key, "issue.closed", 1)
				if held := readBinaryKey(t, database, idempotencyKey); held.rows != 1 {
					t.Fatalf("the key %s has %d rows, want one", idempotencyKey, held.rows)
				}
				var markedByTheClose bool
				readAttemptSQL(t, database.Pool, `
					select coalesce(k.committed_at = e.created_at, false)
					from request_keys k join events e on e.issue_key = $2 and e.type = 'issue.closed'
					where k.idempotency_key = $1`, []any{idempotencyKey, key}, &markedByTheClose)
				if !markedByTheClose {
					t.Fatalf("the key %s was not marked committed by the transaction that closed %s", idempotencyKey, key)
				}

				repeat := process.send(t, route.method, path, body, headers)
				if repeat.status != first.status || !bytes.Equal(repeat.body, first.body) {
					t.Fatalf("the repeat under %s answered %s; want the first answer again, %s", idempotencyKey, repeat, first)
				}
				requireAttemptEvents(t, database, key, "issue.closed", 1)
			})
		}
	}
}

// storedDocumentHead is the version of the document's latest durable update.
func storedDocumentHead(t *testing.T, database *store.Store, artifactID string) int64 {
	t.Helper()
	var head int64
	readAttemptSQL(t, database.Pool, `select coalesce(max(version), 0) from doc_updates where artifact_id = $1`, []any{artifactID}, &head)
	return head
}

// dropTheBlockID takes the block id off the editor's one paragraph, in one transaction, and sends
// the room the update it made, as a browser that wrote the paragraph again without its id would.
// The paragraph's text stays as it was.
func dropTheBlockID(t *testing.T, editor *docstest.Peer) {
	t.Helper()
	fragment := editor.Doc.GetXmlFragment("prosemirror")
	var changeErr error
	if _, err := editor.Send(func(txn *crdt.Transaction) {
		tree, err := pmdoc.ReadInTransaction(txn, fragment)
		if err != nil {
			changeErr = err
			return
		}
		if len(tree.Children) != 1 || tree.Children[0].Type != "paragraph" || tree.Children[0].ID() == "" {
			changeErr = errors.New("the document is not one paragraph with a block id")
			return
		}
		tree.Children[0] = &pmdoc.Node{Type: "paragraph", Children: tree.Children[0].Children}
		changeErr = pmdoc.Update(txn, fragment, tree)
	}); err != nil || changeErr != nil {
		t.Fatalf("the editor's edit: %v %v", err, changeErr)
	}
}

// failFirstSettlementCommit makes the first commit of a settlement that stores an update of
// artifactID's document fail at that commit, in the form of failDocumentUpdateCommits: a constraint
// trigger on doc_updates deferred to the commit, for a row of the document that a settlement's
// transaction inserts, which names itself docs.SettlementApplicationName where the test hooks are
// on. A sequence counts the commits the trigger meets, and its count is outside every transaction,
// so the commit it fails keeps the count and every later settlement commits. name names the
// sequence, the function and the trigger, which stay in the test's own database until it goes.
func failFirstSettlementCommit(t *testing.T, database *store.Store, artifactID, name string) {
	t.Helper()
	for _, statement := range []string{
		fmt.Sprintf(`create sequence %s`, name),
		fmt.Sprintf(`
			create function %[1]s() returns trigger language plpgsql as $$
			begin
				if nextval('%[1]s') = 1 then
					raise exception 'the test fails the first settlement commit of document %%', new.artifact_id;
				end if;
				return null;
			end
			$$`, name),
		fmt.Sprintf(`
			create constraint trigger %[1]s after insert on doc_updates
			deferrable initially deferred for each row
			when (new.artifact_id = '%[2]s' and current_setting('application_name') = '%[3]s')
			execute function %[1]s()`, name, artifactID, docs.SettlementApplicationName),
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("make the first settlement commit of %s fail: %v\n%s", artifactID, err, statement)
		}
	}
}

// holdFailedRoomRecovery holds the next failed eviction of the document's room on the process for
// hold, which delays the room's recovery by as much (POST /_test/room-recovery-holds); zero clears
// a hold no eviction used.
func holdFailedRoomRecovery(t *testing.T, process *dispatchProcess, artifactID string, hold time.Duration) {
	t.Helper()
	process.call(t, http.MethodPost, "/_test/room-recovery-holds",
		encodedBody(t, map[string]any{"artifact_id": artifactID, "delay_ms": hold.Milliseconds()}), http.StatusNoContent)
}
