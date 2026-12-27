package store

import (
	"bytes"
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

const dispatchEligibilityAndOrderVersion = 20261225055545

func TestATickTheEarlierReleaseQueuedWithACycleDecodesAfterTheUpgrade(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	at := time.Date(2026, 12, 25, 5, 0, 0, 0, time.UTC)
	queued := map[string]record.ControllerNotice{
		"LEGION": {Kind: record.TickNotice, Blocked: []record.BlockedIssue{
			{Issue: "LEGION-100", BlockedBy: []string{"LEGION-101"}},
			{Issue: "LEGION-101", BlockedBy: []string{"LEGION-100"}},
			{Issue: "LEGION-120", BlockedBy: []string{"LEGION-900"}},
		}},
		"OTHER": {Kind: record.TickNotice, Blocked: []record.BlockedIssue{
			{Issue: "OTHER-2", BlockedBy: []string{"OTHER-1"}},
		}},
	}
	cycles := map[string]map[string]string{"LEGION": {"LEGION-100": "LEGION-101", "LEGION-101": "LEGION-100"}}
	store := emptyStore(t)
	migrateThrough(t, store, dispatchEligibilityAndOrderVersion-1)
	for project, notice := range queued {
		row, err := record.NewOutboxRow(project, notice, at)
		if err != nil {
			t.Fatalf("queue the tick of %s: %v", project, err)
		}
		payload := row.Payload
		if named := cycles[project]; named != nil {
			payload = withCycles(t, payload, named)
		}
		if _, err := store.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, $2, $3, 0, $4, '')`, string(row.Kind), row.Issue, payload, row.NextAt); err != nil {
			t.Fatalf("insert the tick of %s: %v", project, err)
		}
	}
	rows := func() map[string]record.OutboxRow {
		t.Helper()
		read, err := store.Pool().Query(ctx, `select id, kind, issue, payload from outbox where kind = 'controller_notice' order by id`)
		if err != nil {
			t.Fatalf("read the notice rows: %v", err)
		}
		defer read.Close()
		byProject := map[string]record.OutboxRow{}
		for read.Next() {
			var row record.OutboxRow
			if err := read.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
				t.Fatalf("scan a notice row: %v", err)
			}
			byProject[row.Issue] = row
		}
		if err := read.Err(); err != nil {
			t.Fatalf("read the notice rows: %v", err)
		}
		if len(byProject) != len(queued) {
			t.Fatalf("the outbox holds notice rows of %d projects, want %d: nothing to compare", len(byProject), len(queued))
		}
		return byProject
	}

	before := rows()
	if _, err := record.DecodeOutboxPayload(before["LEGION"]); err == nil {
		t.Fatalf("the tick with a cycle decodes before the upgrade: %s; want it refused, or this test cannot see the fault", before["LEGION"].Payload)
	}
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate up: %v", err)
	}
	after := rows()
	decoded, err := record.DecodeOutboxPayload(after["LEGION"])
	if err != nil {
		t.Fatalf("the tick the earlier release queued with a cycle does not decode after the upgrade: %v\n%s", err, after["LEGION"].Payload)
	}
	if got, ok := decoded.(record.ControllerNotice); !ok || got.Kind != record.TickNotice || !reflect.DeepEqual(got.Blocked, queued["LEGION"].Blocked) {
		t.Errorf("the tick after the upgrade decodes as\n%#v\nwant a tick whose blocked rows are the rows queued, in their order\n%#v", decoded, queued["LEGION"].Blocked)
	}
	if !bytes.Equal(after["OTHER"].Payload, before["OTHER"].Payload) {
		t.Errorf("the upgrade rewrote a tick with no cycle: %s, want %s", after["OTHER"].Payload, before["OTHER"].Payload)
	}
}
