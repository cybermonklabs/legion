package store

import (
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

const closedCheckControllerCopiesVersion = 20261228153524

const closedCheckControllerCopiesRelease = "the release that sends the controller no copy of a fail after a close"

const closedCheckOutbox = `select id::text || ' ' || kind || ' ' || coalesce(payload->>'kind', '') from outbox order by id`

func seedClosedCheckControllerCopies(t *testing.T, st *Store) record.OutboxRow {
	t.Helper()
	child, err := record.NewOutboxRow("LEGION-2", record.ClosedChildCheckNotice{
		Notice: record.Notice{Kind: record.ClosedCheckFailedNotice, Role: claim.RoleArchitect, Reason: "Dispatch recorded failure result-9 at commit c0de."},
		Proof: record.ClosedChildNoticeProof{Parent: "LEGION-1", ParentTask: "default", Tree: "LEGION-1", Generation: 1,
			CloseEvent: 40, CloseSeq: 7, ResultEvent: 41, ResultSeq: 8, ResultID: "result-9"},
	}, time.Now())
	if err != nil {
		t.Fatalf("the closed child's notice for its parent's architect is refused: %v", err)
	}
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
		('LEGION-1', 'LEGION-1', 'LEGION', 'root', 'implementing', 1, 'in_progress', 'm', 1),
		('LEGION-2', 'LEGION-1', 'LEGION', 'child', 'implementing', 1, 'in_progress', 'n', 1)`)
	execAll(t, st, fmt.Sprintf(`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error) values
		(1, 'controller_notice', 'LEGION-1', '{"kind":"closed-check-failed","reason":"LEGION-1 closed on its checks, and check c-done then recorded a fail: result result-9."}', 2, now(), 'no live holder'),
		(2, 'controller_notice', 'LEGION', '{"kind":"memory-guard-kill","role":"controller","reason":"the pod ran out of memory"}', 0, now(), ''),
		(3, 'notice', 'LEGION-2', '%s', 0, now(), '')`, child.Payload))
	return child
}

func TestTheUpgradeDropsEachQueuedControllerCopyOfAFailAfterAClose(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, closedCheckControllerCopiesVersion-1)
	child := seedClosedCheckControllerCopies(t, st)
	if got, want := rowsAsText(t, st, closedCheckOutbox), []string{
		"1 controller_notice closed-check-failed", "2 controller_notice memory-guard-kill", "3 notice closed-check-failed",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the outbox before the upgrade holds %q, want %q: this test would pass while deleting nothing", got, want)
	}
	queued := record.OutboxRow{ID: 1, Kind: record.OutboxKindControllerNotice, Issue: "LEGION-1",
		Payload: []byte(`{"kind":"closed-check-failed","reason":"LEGION-1 closed on its checks, and check c-done then recorded a fail: result result-9."}`)}
	if _, err := record.DecodeOutboxPayload(queued); err == nil {
		t.Fatal("this release still reads a queued controller copy of a fail after a close, so the upgrade would delete a row it can run")
	}

	if applied := migrateThrough(t, st, closedCheckControllerCopiesVersion); applied != 1 {
		t.Fatalf("migrate through the dropped controller copies applied %d migrations, want this one", applied)
	}
	if got, want := rowsAsText(t, st, closedCheckOutbox), []string{
		"2 controller_notice memory-guard-kill", "3 notice closed-check-failed",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the outbox after the upgrade holds %q, want %q: the controller copy gone, "+
			"the other controller notice and the parent architect's notice of the closed child as they were", got, want)
	}
	kept := record.OutboxRow{ID: 3, Kind: record.OutboxKindNotice, Issue: "LEGION-2"}
	if err := st.Pool().QueryRow(t.Context(), `select payload from outbox where id = 3`).Scan(&kept.Payload); err != nil {
		t.Fatal(err)
	}
	if payload, err := record.DecodeOutboxPayload(kept); err != nil {
		t.Errorf("the closed child's notice left by the upgrade does not decode: %v", err)
	} else if want, _ := record.DecodeOutboxPayload(child); !reflect.DeepEqual(payload, want) {
		t.Errorf("the closed child's notice reads %#v after the upgrade, want %#v", payload, want)
	}
}

func TestTheWayBackOfTheDroppedControllerCopiesRunsTwiceAndRollsForward(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, closedCheckControllerCopiesVersion-1)
	fresh := schemaShape(t, st)
	if applied := migrateThrough(t, st, closedCheckControllerCopiesVersion); applied != 1 {
		t.Fatalf("migrate through the dropped controller copies applied %d migrations, want this one", applied)
	}
	conn := openWayBackConn(t, st)
	block := wayBackOf(t, closedCheckControllerCopiesVersion, closedCheckControllerCopiesRelease)
	for run := 1; run <= 2; run++ {
		if _, err := conn.run(t, block, ""); err != nil {
			t.Fatalf("run %d of the way back: %v", run, err)
		}
		if got := timesRecorded(t, st, closedCheckControllerCopiesVersion); got != 0 {
			t.Fatalf("after run %d of the way back schema_version holds %d rows of this migration, want none", run, got)
		}
		if got := schemaShape(t, st); !slices.Equal(got, fresh) {
			extra, missing := shapeDiff(got, fresh)
			t.Errorf("run %d of the way back changed the schema: extra %q, missing %q", run, extra, missing)
		}
	}
	seedClosedCheckControllerCopies(t, st)
	if applied := migrateThrough(t, st, closedCheckControllerCopiesVersion); applied != 1 {
		t.Fatalf("the roll forward applied %d migrations, want this one again", applied)
	}
	if got, want := rowsAsText(t, st, closedCheckOutbox), []string{
		"2 controller_notice memory-guard-kill", "3 notice closed-check-failed",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the outbox after the roll forward holds %q, want %q", got, want)
	}
}
