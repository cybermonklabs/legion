package store

import (
	"bytes"
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

const todoWakeWayBackSQL = "todo_wake_way_back.sql"

func TestTheTodoWakeWayBackReleasesOnlyItsProjectsHeldTodosAtTheirOriginalDue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	at := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	// The release that held todo wakes held each at this due; this release writes none.
	heldAt := time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)
	insert := func(issue string, kind record.OutboxKind, payload []byte, created, next time.Time) record.OutboxRow {
		t.Helper()
		row := record.OutboxRow{Kind: kind, Issue: issue, Payload: payload, CreatedAt: created, NextAt: next}
		if err := st.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, created_at, next_at, last_error)
			values ($1, $2, $3, 0, $4, $5, '') returning id`, string(row.Kind), issue, row.Payload, created, next).Scan(&row.ID); err != nil {
			t.Fatalf("insert row for %s: %v", issue, err)
		}
		return row
	}
	payload := func(value record.OutboxPayload) []byte {
		t.Helper()
		row, err := record.NewOutboxRow("LEGION-1", value, at)
		if err != nil {
			t.Fatalf("build a %s row: %v", value.OutboxKind(), err)
		}
		return row.Payload
	}
	todo := []byte(`{"kind": "todo"}`)
	first := insert("LEGION-1", record.OutboxKindControllerNotice, todo, at, heldAt)
	second := insert("LEGION-2", record.OutboxKindControllerNotice, todo, at.Add(5*time.Second), heldAt)
	unchanged := []record.OutboxRow{
		insert("OTHER-1", record.OutboxKindControllerNotice, todo, at, heldAt),
		insert("LEGIONX-1", record.OutboxKindControllerNotice, todo, at, heldAt),
		insert("LEGION-3", record.OutboxKindControllerNotice, payload(record.ControllerNotice{Kind: record.TickNotice}), at, heldAt),
		insert("LEGION-4", record.OutboxKindControllerNotice, todo, at, at.Add(30*time.Second)),
		insert("LEGION-5", record.OutboxKindControllerNotice, todo, at, at.Add(time.Minute)),
		insert("LEGION-6", record.OutboxKindNotice, payload(record.Notice{Kind: "held", Role: claim.RoleArchitect, Reason: "waiting"}), at, record.CatchUpHeldAt),
	}
	read := func(want record.OutboxRow) record.OutboxRow {
		t.Helper()
		var got record.OutboxRow
		if err := st.Pool().QueryRow(ctx, `select id, kind, issue, payload, created_at, next_at from outbox where id = $1`, want.ID).
			Scan(&got.ID, &got.Kind, &got.Issue, &got.Payload, &got.CreatedAt, &got.NextAt); err != nil {
			t.Fatalf("read row %d: %v", want.ID, err)
		}
		return got
	}
	for i, row := range unchanged {
		unchanged[i] = read(row)
	}
	first, second = read(first), read(second)
	statement := procedureSQL(t, todoWakeWayBackSQL, "LEGION")
	for run, wantChanges := range []int64{2, 0} {
		tag, err := st.Pool().Exec(ctx, statement, pgx.QueryExecModeSimpleProtocol)
		if err != nil {
			t.Fatalf("run %d of the todo wake way back: %v", run+1, err)
		}
		if tag.RowsAffected() != wantChanges {
			t.Errorf("run %d changed %d rows, want %d", run+1, tag.RowsAffected(), wantChanges)
		}
		for _, before := range []record.OutboxRow{first, second} {
			after := read(before)
			if after.ID != before.ID || after.Kind != before.Kind || after.Issue != before.Issue ||
				!bytes.Equal(after.Payload, before.Payload) || !after.CreatedAt.Equal(before.CreatedAt) ||
				!after.NextAt.Equal(before.CreatedAt.Add(30*time.Second)) {
				t.Errorf("run %d: released row = %+v, want original %+v due at original created_at + 30 seconds", run+1, after, before)
			}
		}
		for _, before := range unchanged {
			if after := read(before); !reflect.DeepEqual(after, before) {
				t.Errorf("run %d changed unrelated row: before %+v, after %+v", run+1, before, after)
			}
		}
	}
}
