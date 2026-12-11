package store

import (
	"bytes"
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const todoWakeWayBackExtract = "todo_wake_way_back_extract.txt"

// With the project's daemon stopped, the way back releases only that project's held controller
// todo notices. It keeps each event's issue, payload and original due time; other projects,
// notice kinds and already-released rows remain byte-for-byte unchanged. Repeating it is a no-op.
func TestTheTodoWakeWayBackReleasesOnlyItsProjectsHeldTodosAtTheirOriginalDue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	at := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	insert := func(issue string, payload record.OutboxPayload, created, next time.Time) record.OutboxRow {
		t.Helper()
		row, err := record.NewOutboxRow(issue, payload, next)
		if err != nil {
			t.Fatalf("build row for %s: %v", issue, err)
		}
		row.CreatedAt = created
		if err := st.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, created_at, next_at, last_error)
			values ($1, $2, $3, 0, $4, $5, '') returning id`, string(row.Kind), issue, row.Payload, created, next).Scan(&row.ID); err != nil {
			t.Fatalf("insert row for %s: %v", issue, err)
		}
		return row
	}
	todo := record.ControllerNotice{Kind: record.TodoNotice}
	first := insert("LEGION-1", todo, at, record.TodoHeldAt)
	second := insert("LEGION-2", todo, at.Add(5*time.Second), record.TodoHeldAt)
	unchanged := []record.OutboxRow{
		insert("OTHER-1", todo, at, record.TodoHeldAt),
		insert("LEGIONX-1", todo, at, record.TodoHeldAt),
		insert("LEGION-3", record.ControllerNotice{Kind: record.TickNotice}, at, record.TodoHeldAt),
		insert("LEGION-4", todo, at, at.Add(30*time.Second)),
		insert("LEGION-5", todo, at, at.Add(time.Minute)),
		insert("LEGION-6", record.Notice{Kind: "held", Role: claim.RoleArchitect, Reason: "waiting"}, at, record.CatchUpHeldAt),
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
	// Capture jsonb's stored representation before the SQL, rather than compare its key order
	// with the encoder's input bytes.
	for i, row := range unchanged {
		unchanged[i] = read(row)
	}
	first, second = read(first), read(second)
	statement := wayBackExtractFor(t, todoWakeWayBackExtract, "LEGION")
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
			payload, err := record.DecodeOutboxPayload(after)
			if err != nil || !reflect.DeepEqual(payload, todo) {
				t.Errorf("run %d: earlier-compatible payload = %#v, %v; want %#v", run+1, payload, err, todo)
			}
		}
		for _, before := range unchanged {
			if after := read(before); !reflect.DeepEqual(after, before) {
				t.Errorf("run %d changed unrelated row: before %+v, after %+v", run+1, before, after)
			}
		}
	}
}
