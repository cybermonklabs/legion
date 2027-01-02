//go:build testhooks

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

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAKeyedCloseThatSettlesFirstRunsAgainAfterItsOwnConflict(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	process := startDispatchThatSettlesOnlyForAClose(t, database)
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

		preparesInside bool
	}{
		{
			name: "patch", method: http.MethodPatch,
			path: func(key string) string { return "/api/v2/issues/" + key },
			body: func(*testing.T, string) string { return `{"status":"done"}` },
		},
		{
			name: "patch_state", method: http.MethodPatch,
			path: func(key string) string { return "/api/v2/issues/" + key },
			body: func(*testing.T, string) string { return `{"state":"done","reason":"The work is done."}` },

			preparesInside: true,
		},
		{
			name: "patch_status_write", method: http.MethodPatch,
			path: func(key string) string { return "/api/v2/issues/" + key },
			body: func(t *testing.T, key string) string {
				return fmt.Sprintf(`{"status":"done","expected_sequence":%d,"write_id":%q}`, lastSeq(t, key), uuid.NewString())
			},
		},
		{
			name: "status_write", method: http.MethodPost,
			path: func(key string) string { return "/api/v2/issues/" + key + "/status-writes" },
			body: func(t *testing.T, key string) string {
				return fmt.Sprintf(`{"status":"done","expected_sequence":%d,"write_id":%q}`, lastSeq(t, key), uuid.NewString())
			},
		},
	}
	const spec = "A spec the close settles."
	for _, failsRoom := range []bool{false, true} {
		for _, route := range routes {
			if failsRoom && route.preparesInside {
				continue
			}
			name := "plain_" + route.name
			if failsRoom {
				name = "failed_room_" + route.name
			}
			t.Run(name, func(t *testing.T) {
				key, artifact := process.createIssueIn(t, project, "Close after its settlement: "+name, spec)
				waitForSettlementOwed(t, database, artifact, true)
				if failsRoom {
					openRoomThatItsFirstSettlementFails(t, process, database, artifact, spec, route.name)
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

				attempts := requireRetriedBinaryWrite(t, process, route.method, path, "40001", "", fault, http.StatusOK)
				if attempts[0].WritingTransactions != 1 || len(attempts[0].Durable) != 0 {
					t.Fatalf("the first attempt counted %d writing transactions and was made durable by %q; want the close's own "+
						"transaction alone, refused, and nothing durable: the settlement's commit is no write of the attempt",
						attempts[0].WritingTransactions, attempts[0].Durable)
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

func TestACloseWhoseClientLeavesWhileItsNextAttemptWaitsForARoomDoesNotRunAgain(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	process := startDispatchThatSettlesOnlyForAClose(t, database)
	const project = "LEAVE"
	process.createProject(t, project, "A close whose client leaves")
	beforeMetrics := process.call(t, http.MethodGet, "/metrics", "", http.StatusOK)
	const spec = "A spec the close settles."
	for _, write := range []struct {
		name, requestKey string
	}{
		{"unkeyed", ""},
		{"keyed", "half-closed-close"},
	} {
		t.Run(write.name, func(t *testing.T) {
			key, artifact := process.createIssueIn(t, project, "Close from a client that half-closes: "+write.name, spec)
			waitForSettlementOwed(t, database, artifact, true)
			browser := openRoomThatItsFirstSettlementFails(t, process, database, artifact, spec, write.name)
			before := readAttemptDocument(t, database, artifact)
			var status string
			readAttemptSQL(t, database.Pool, `select status from issues where key = $1`, []any{key}, &status)
			holdFailedRoomRecovery(t, process, artifact, heldUntilReleased)
			defer holdFailedRoomRecovery(t, process, artifact, 0)

			path := "/api/v2/issues/" + key
			fault := armBinaryConflict(t, process, http.MethodPatch, path, "40001", 1, 1, "before_first_write")
			headers := asUser(dispatchTestLogin)
			if write.requestKey != "" {
				headers = asKeyed(dispatchTestLogin, write.requestKey)
			}
			userAgent := "close-attempts-half-close-" + write.name
			conn := sendBinaryHalfCloseRequest(t, process, http.MethodPatch, path, `{"status":"done"}`, userAgent, headers)
			testwait.Until(t, "the close's first attempt to conflict", func() ([]binaryWriteAttempt, bool) {
				attempts := readBinaryWriteAttempts(t, process, http.MethodPatch, path)
				return attempts, len(attempts) != 0
			})
			answer := closeWriteAndReadBinaryAnswer(t, conn)
			holdFailedRoomRecovery(t, process, artifact, 0)
			requireBinaryWriteConflict(t, answer, write.requestKey)
			requireBinaryClosedRequestLog(t, process, userAgent)

			attempts := readBinaryWriteAttempts(t, process, http.MethodPatch, path)
			requireBinaryAttemptRequest(t, attempts, "", 1)
			attempts[0].requireConflict(t, http.StatusInternalServerError, "40001", "", fault)
			if len(attempts[0].Rooms) == 0 {
				t.Fatalf("the client left while the close waited for no room; want the room of %s, which its settlement failed", artifact)
			}
			for _, room := range attempts[0].Rooms {
				if room.ArtifactID != artifact || room.FailedAt.IsZero() || !room.RecoveredAt.IsZero() {
					t.Fatalf("the client left while the close waited for %+v; want the room of %s, failed and not back", attempts[0].Rooms, artifact)
				}
			}
			requireAttemptIssueStatus(t, database, key, status)
			requireAttemptEvents(t, database, key, "issue.closed", 0)
			requireAttemptDocument(t, readAttemptDocument(t, database, artifact), before.versions, before.markdown)
			if write.requestKey != "" {
				if row := readBinaryKey(t, database, write.requestKey); row.rows != 0 {
					t.Fatalf("the half-closed close left %+v under the key, want no row", row)
				}
			}
			testwait.Receive(t, "the failed room's browser connection to end", browser.Ended)
		})
	}
	after := process.call(t, http.MethodGet, "/metrics", "", http.StatusOK)
	requireWriteCounterDeltas(t, beforeMetrics, after, "PATCH /api/v2/issues/{key}", 0, 2)
}

func startDispatchThatSettlesOnlyForAClose(t *testing.T, database *store.Store) *dispatchProcess {
	t.Helper()
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{
		SettleDelay: time.Hour,
	})
	process.waitHealthy(t)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("%s\n%s", dispatchOutputHeading, process.Output.String())
		}
	})
	return process
}

const (
	roomRecoveryHold  = 2 * time.Second
	heldUntilReleased = 10 * time.Minute
)

func holdFailedRoomRecovery(t *testing.T, process *dispatchProcess, artifactID string, hold time.Duration) {
	t.Helper()
	process.call(t, http.MethodPost, "/api/v1/artifacts/_test/recovery-holds",
		encodedBody(t, map[string]any{"artifact_id": artifactID, "delay_ms": hold.Milliseconds()}), http.StatusNoContent)
}

func openRoomThatItsFirstSettlementFails(t *testing.T, process *dispatchProcess, database *store.Store, artifactID, spec, name string) *docstest.Peer {
	t.Helper()
	editor := process.openEditor(t, artifactID, spec+"\n")
	before := storedDocumentHead(t, database, artifactID)
	if err := rewriteDocument(editor, func(tree *pmdoc.Node) error {
		if len(tree.Children) != 1 || tree.Children[0].Type != "paragraph" || tree.Children[0].ID() == "" {
			return errors.New("the document is not one paragraph with a block id")
		}
		tree.Children[0] = &pmdoc.Node{Type: "paragraph", Children: tree.Children[0].Children}
		return nil
	}); err != nil {
		t.Fatalf("the editor's edit: %v", err)
	}
	testwait.Until(t, "the editor's update to be stored", func() (int64, bool) {
		head := storedDocumentHead(t, database, artifactID)
		return head, head > before
	})
	failFirstSettlementCommit(t, database, artifactID, "fail_settlement_commit_"+name)
	return editor
}

func storedDocumentHead(t *testing.T, database *store.Store, artifactID string) int64 {
	t.Helper()
	var head int64
	readAttemptSQL(t, database.Pool, `select coalesce(max(version), 0) from doc_updates where artifact_id = $1`, []any{artifactID}, &head)
	return head
}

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
			when (new.artifact_id = '%[2]s' and split_part(current_setting('application_name'), ' ', 1) = '%[3]s')
			execute function %[1]s()`, name, artifactID, docs.SettlementApplicationName),
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("make the first settlement commit of %s fail: %v\n%s", artifactID, err, statement)
		}
	}
}
