package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const closedCheckControllerNoticesVersion = 20261228044735

const closedCheckControllerNoticesRelease = "the release whose controller is told no check fail after a close"

// queuedClosedCheckControllerNotice is the payload that workflow.Engine.tellClosedCheckFailed of an
// earlier release queued for the controller.
const queuedClosedCheckControllerNotice = `{"kind": "closed-check-failed", "reason": "LEGION-2 closed by its checks, and check c-done then recorded a fail: result result-9."}`

const outboxRowsAsText = `select id::text || ' ' || kind || ' ' || payload::text from outbox order by id`

// queueClosedCheckOutbox queues the earlier release's controller copy of a fail after a close, then
// three rows this release writes: a controller notice of another kind, the architect's notice of the
// closed-check-failed kind with its proof, and an architect's notice of another kind. It returns the
// three rows that stay.
func queueClosedCheckOutbox(t *testing.T, store *Store) []string {
	t.Helper()
	execAll(t, store, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('controller_notice', 'LEGION-2', '`+queuedClosedCheckControllerNotice+`', 0, now(), '')`)
	at := time.Date(2026, 12, 28, 5, 0, 0, 0, time.UTC)
	for _, payload := range []record.OutboxPayload{
		record.ControllerNotice{Kind: record.TreeStalledNotice, Reason: "LEGION-2 has stopped. The tree has been quiet for 7.0 hours."},
		record.ClosedChildCheckNotice{
			Notice: record.Notice{Kind: record.ClosedCheckFailedNotice, Role: claim.RoleArchitect, Reason: "Dispatch recorded failure result-9 at commit c0de."},
			Proof: record.ClosedChildNoticeProof{Parent: "LEGION-1", ParentTask: "default", Tree: "LEGION-1", Generation: 2,
				CloseEvent: 40, CloseSeq: 7, ResultEvent: 41, ResultSeq: 8, ResultID: "result-9"},
		},
		record.Notice{Kind: "checks-unapproved", Role: claim.RoleArchitect, Reason: "The approved Verification document of LEGION-2 no longer holds check c-done."},
	} {
		row, err := record.NewOutboxRow("LEGION-2", payload, at)
		if err != nil {
			t.Fatalf("this release refuses the %T it writes: %v", payload, err)
		}
		if _, err := store.Pool().Exec(t.Context(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, $2, $3::jsonb, 0, $4, '')`, string(row.Kind), row.Issue, string(row.Payload), row.NextAt); err != nil {
			t.Fatalf("queue the %s row: %v", row.Kind, err)
		}
	}
	rows := rowsAsText(t, store, outboxRowsAsText)
	if len(rows) != 4 {
		t.Fatalf("the outbox holds %d rows (%q), want the four queued", len(rows), rows)
	}
	return rows[1:]
}

// undecodedOutboxRows reads each outbox row with this release's record.DecodeOutboxPayload and
// returns each refusal.
func undecodedOutboxRows(t *testing.T, store *Store) []string {
	t.Helper()
	rows, err := store.Pool().Query(t.Context(), `select id, kind, issue, payload from outbox order by id`)
	if err != nil {
		t.Fatalf("read the outbox: %v", err)
	}
	defer rows.Close()
	var refused []string
	for rows.Next() {
		var row record.OutboxRow
		var kind string
		if err := rows.Scan(&row.ID, &kind, &row.Issue, &row.Payload); err != nil {
			t.Fatalf("read an outbox row: %v", err)
		}
		row.Kind = record.OutboxKind(kind)
		if _, err := record.DecodeOutboxPayload(row); err != nil {
			refused = append(refused, fmt.Sprintf("%s: %v", row.Kind, err))
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the outbox: %v", err)
	}
	return refused
}

func TestTheQueuedControllerCopiesOfAFailAfterACloseLeaveTheOutbox(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, closedCheckControllerNoticesVersion-1)
	kept := queueClosedCheckOutbox(t, store)
	if refused := undecodedOutboxRows(t, store); len(refused) != 1 ||
		!strings.HasPrefix(refused[0], `controller_notice: `) || !strings.Contains(refused[0], `unknown controller notice kind "closed-check-failed"`) {
		t.Fatalf("before the migration this release refuses %q, want the queued controller copy of the fail alone: this test would pass with nothing to delete", refused)
	}

	if applied := migrateThrough(t, store, closedCheckControllerNoticesVersion); applied != 1 {
		t.Fatalf("migrate through the closed-check controller notices applied %d migrations, want this one", applied)
	}
	if got := rowsAsText(t, store, outboxRowsAsText); !slices.Equal(got, kept) {
		t.Errorf("the outbox after the migration = %q, want %q: the controller copy of a fail after a close goes, and a controller notice of another kind, "+
			"the architect's notice of that kind and an architect's notice of another kind stay as they were", got, kept)
	}
	if refused := undecodedOutboxRows(t, store); len(refused) != 0 {
		t.Errorf("after the migration this release refuses the outbox rows %q", refused)
	}

	conn := openWayBackConn(t, store)
	block := wayBackOf(t, closedCheckControllerNoticesVersion, closedCheckControllerNoticesRelease)
	for run := 1; run <= 2; run++ {
		if _, err := conn.run(t, block, ""); err != nil {
			t.Fatalf("run %d of the way back: %v", run, err)
		}
		if got := timesRecorded(t, store, closedCheckControllerNoticesVersion); got != 0 {
			t.Fatalf("after run %d of the way back schema_version holds %d rows of this migration, want none", run, got)
		}
		if got := rowsAsText(t, store, outboxRowsAsText); !slices.Equal(got, kept) {
			t.Fatalf("after run %d of the way back the outbox = %q, want %q", run, got, kept)
		}
	}
	execAll(t, store, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('controller_notice', 'LEGION-2', '`+queuedClosedCheckControllerNotice+`', 0, now(), '')`)
	if applied := migrateThrough(t, store, closedCheckControllerNoticesVersion); applied != 1 {
		t.Fatalf("the roll forward applied %d migrations, want this one again", applied)
	}
	if got := rowsAsText(t, store, outboxRowsAsText); !slices.Equal(got, kept) {
		t.Errorf("the outbox after the roll forward = %q, want %q: the copy the release before queued goes again", got, kept)
	}
}
